package direct

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/authn/authntest"
)

// Synthetic material for the direct provider tests. Nothing here is real
// personal data, and no failure message prints any of these values.
const (
	testBaseTime    = "2026-01-02T03:04:05Z"
	testComparison  = "0123"
	testClassicID   = "SYNTH-CLASSIC-ID"
	testClassicPhn  = "SYNTH-CLASSIC-PHONE"
	testMobileID    = "SYNTH-MOBILE-ID"
	testMobilePhone = "SYNTH-MOBILE-PHONE"
)

// scriptedRuntime wraps authntest.Runtime to count how often an attempt asks
// for saved inputs: a direct attempt must fetch them exactly once.
type scriptedRuntime struct {
	*authntest.Runtime
	inputs int
}

func newScriptedRuntime(base time.Time) *scriptedRuntime {
	return &scriptedRuntime{Runtime: &authntest.Runtime{At: base}}
}

func (r *scriptedRuntime) Inputs(ctx context.Context) (authn.Input, error) {
	r.inputs++
	return r.Runtime.Inputs(ctx)
}

// recordedCall is one portal JSON operation of an attempt.
type recordedCall struct {
	key  string
	at   time.Time
	body any
}

func testBase(t *testing.T) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, testBaseTime)
	if err != nil {
		t.Fatalf("test base time does not parse: %v", err)
	}
	return at
}

func bindOrFail(t *testing.T, key string, cfg Config) authn.Binding {
	t.Helper()
	b := Bind(key, cfg)
	if b.Provider == nil {
		t.Fatal("Bind returned a binding without a provider")
	}
	return b
}

func offerFor(t *testing.T, b authn.Binding, method authn.Method) authn.Offer {
	t.Helper()
	for _, o := range b.Provider.Offers() {
		if o.Method == method {
			return o
		}
	}
	t.Fatal("the provider did not offer the requested method")
	return authn.Offer{}
}

func runAttempt(t *testing.T, b authn.Binding, method authn.Method, rt authn.Runtime) (authn.Proof, error) {
	t.Helper()
	offer := offerFor(t, b, method)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return b.Provider.Run(ctx, rt, offer, authn.Start{})
}

// writeAnswer marshals v into the raw JSON destination a direct phase codec
// asks the runtime to fill.
func writeAnswer(out any, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dst, ok := out.(*json.RawMessage)
	if !ok {
		return errors.New("test runtime: unexpected answer destination")
	}
	*dst = raw
	return nil
}

func callKeys(calls []recordedCall) []string {
	keys := make([]string, len(calls))
	for i, c := range calls {
		keys[i] = c.key
	}
	return keys
}

func testRoutes(keys ...string) []authn.Route {
	routes := make([]authn.Route, len(keys))
	for i, key := range keys {
		routes[i] = authn.Route{Key: key, Method: "POST", Path: "/auth/" + key}
	}
	return routes
}

type qrAnswer struct {
	Frame     string `json:"frame"`
	Done      bool   `json:"done"`
	RefreshMS int    `json:"refresh_ms"`
	PollMS    int    `json:"poll_ms"`
}

func qrExchange() Exchange {
	return Exchange{
		Init:    "qr-init",
		Refresh: "qr-refresh",
		Status:  "qr-status",
		Body:    FixedJSON(map[string]string{"application": "SYNTH-APP"}),
		Parse: func(phase Phase, raw []byte) (Step, error) {
			var ans qrAnswer
			if err := json.Unmarshal(raw, &ans); err != nil {
				return Step{}, err
			}
			if ans.Done {
				return Step{Result: Authenticated}, nil
			}
			return Step{
				Result:       Pending,
				PNGDataURI:   ans.Frame,
				RefreshEvery: time.Duration(ans.RefreshMS) * time.Millisecond,
				PollEvery:    time.Duration(ans.PollMS) * time.Millisecond,
			}, nil
		},
	}
}

func qrConfig() Config {
	return Config{
		Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
		QR:        qrExchange,
	}
}

// checkCallTimes asserts the exact offset of every recorded portal call and
// never prints request bodies or values.
func checkCallTimes(t *testing.T, calls []recordedCall, base time.Time, want []time.Duration) {
	t.Helper()
	if len(calls) != len(want) {
		t.Errorf("the attempt sent %d portal request(s), want %d", len(calls), len(want))
		return
	}
	for i, c := range calls {
		at := base.Add(want[i])
		if !c.at.Equal(at) {
			t.Errorf("call %d happened at offset %v, want offset %v", i, c.at.Sub(base), want[i])
		}
	}
}

// checkPromptFrames asserts the fresh frame and frame expiry of every prompt.
func checkPromptFrames(t *testing.T, prompts []authn.Prompt, base time.Time, frames []string, wantUntil []time.Duration) {
	t.Helper()
	if len(prompts) != len(frames) {
		t.Fatalf("the attempt showed %d prompt(s), want %d", len(prompts), len(frames))
	}
	for i, p := range prompts {
		if p.Surface != authn.SurfaceQRPNG {
			t.Errorf("prompt %d has surface %q, want the QR picture surface", i, p.Surface)
		}
		if p.PNGDataURI != frames[i] {
			t.Errorf("prompt %d did not carry the expected fresh frame", i)
		}
		if p.DeviceLink != "" || p.ControlCode != "" {
			t.Errorf("prompt %d carried a payload from another surface", i)
		}
		want := base.Add(wantUntil[i])
		if !p.FrameUntil.Equal(want) {
			t.Errorf("prompt %d expires at offset %v, want offset %v", i, p.FrameUntil.Sub(base), want.Sub(base))
		}
	}
}

// TestFramesAtOneStatusAtThree checks the independent dual cadence of one QR
// exchange: frames refresh on the provider's interval, status polls on its
// own interval, the status poll wins a tie, a tied refresh still runs after a
// pending status, only genuinely missed frames are skipped, and every prompt
// carries the freshest frame with a refreshed expiry on the attempt clock.
func TestFramesAtOneStatusAtThree(t *testing.T) {
	t.Run("one second frames three second status", func(t *testing.T) {
		base := testBase(t)
		b := bindOrFail(t, "native", qrConfig())
		rt := newScriptedRuntime(base)

		frames := []string{
			"SYNTH-FRAME-0", "SYNTH-FRAME-1", "SYNTH-FRAME-2",
			"SYNTH-FRAME-3", "SYNTH-FRAME-4", "SYNTH-FRAME-5",
		}
		var calls []recordedCall
		refreshCount, statusCount := 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
			switch key {
			case "qr-init":
				return writeAnswer(out, qrAnswer{Frame: frames[0], RefreshMS: 1000, PollMS: 3000})
			case "qr-refresh":
				refreshCount++
				if refreshCount >= len(frames) {
					return errors.New("test: more refresh calls than scripted frames")
				}
				return writeAnswer(out, qrAnswer{Frame: frames[refreshCount], RefreshMS: 1000, PollMS: 3000})
			case "qr-status":
				statusCount++
				return writeAnswer(out, qrAnswer{Done: statusCount >= 2, RefreshMS: 1000, PollMS: 3000})
			default:
				return errors.New("test: unexpected route key")
			}
		}

		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("the QR attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the QR attempt did not return a SessionInJar proof")
		}

		wantKeys := []string{
			"qr-init", "qr-refresh", "qr-refresh", "qr-status",
			"qr-refresh", "qr-refresh", "qr-refresh", "qr-status",
		}
		if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("portal calls = %v, want the dual cadence %v", got, wantKeys)
		}
		wantOffsets := []time.Duration{
			0, time.Second, 2 * time.Second, 3 * time.Second,
			3 * time.Second, 4 * time.Second, 5 * time.Second, 6 * time.Second,
		}
		checkCallTimes(t, calls, base, wantOffsets)
		if refreshCount != 5 || statusCount != 2 {
			t.Errorf("refresh calls = %d and status calls = %d, want 5 and 2", refreshCount, statusCount)
		}
		if !rt.At.Equal(base.Add(6 * time.Second)) {
			t.Errorf("the attempt ended at offset %v, want 6s", rt.At.Sub(base))
		}

		wantUntil := []time.Duration{
			time.Second, 2 * time.Second, 3 * time.Second,
			4 * time.Second, 5 * time.Second, 6 * time.Second,
		}
		checkPromptFrames(t, rt.Prompts, base, frames, wantUntil)
	})

	t.Run("one second polling one second refresh", func(t *testing.T) {
		base := testBase(t)
		b := bindOrFail(t, "native", qrConfig())
		rt := newScriptedRuntime(base)

		frames := []string{"SYNTH-FRAME-0", "SYNTH-FRAME-1", "SYNTH-FRAME-2"}
		var calls []recordedCall
		refreshCount, statusCount := 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
			switch key {
			case "qr-init":
				return writeAnswer(out, qrAnswer{Frame: frames[0], RefreshMS: 1000, PollMS: 1000})
			case "qr-refresh":
				refreshCount++
				if refreshCount >= len(frames) {
					return errors.New("test: more refresh calls than scripted frames")
				}
				return writeAnswer(out, qrAnswer{Frame: frames[refreshCount], RefreshMS: 1000, PollMS: 1000})
			case "qr-status":
				statusCount++
				return writeAnswer(out, qrAnswer{Done: statusCount >= 3, RefreshMS: 1000, PollMS: 1000})
			default:
				return errors.New("test: unexpected route key")
			}
		}

		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("the QR attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the QR attempt did not return a SessionInJar proof")
		}

		wantKeys := []string{"qr-init", "qr-status", "qr-refresh", "qr-status", "qr-refresh", "qr-status"}
		if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("portal calls = %v, want status then tied refresh at each second", got)
		}
		wantOffsets := []time.Duration{
			0, time.Second, time.Second,
			2 * time.Second, 2 * time.Second, 3 * time.Second,
		}
		checkCallTimes(t, calls, base, wantOffsets)
		if refreshCount != 2 || statusCount != 3 {
			t.Errorf("refresh calls = %d and status calls = %d, want 2 and 3", refreshCount, statusCount)
		}
		wantUntil := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}
		checkPromptFrames(t, rt.Prompts, base, frames, wantUntil)
	})

	t.Run("one second polling longer refresh", func(t *testing.T) {
		base := testBase(t)
		b := bindOrFail(t, "native", qrConfig())
		rt := newScriptedRuntime(base)

		frames := []string{"SYNTH-FRAME-0", "SYNTH-FRAME-1"}
		var calls []recordedCall
		refreshCount, statusCount := 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
			switch key {
			case "qr-init":
				return writeAnswer(out, qrAnswer{Frame: frames[0], RefreshMS: 2500, PollMS: 1000})
			case "qr-refresh":
				refreshCount++
				if refreshCount >= len(frames) {
					return errors.New("test: more refresh calls than scripted frames")
				}
				return writeAnswer(out, qrAnswer{Frame: frames[refreshCount], RefreshMS: 2500, PollMS: 1000})
			case "qr-status":
				statusCount++
				return writeAnswer(out, qrAnswer{Done: statusCount >= 5, RefreshMS: 2500, PollMS: 1000})
			default:
				return errors.New("test: unexpected route key")
			}
		}

		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("the QR attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the QR attempt did not return a SessionInJar proof")
		}

		wantKeys := []string{"qr-init", "qr-status", "qr-status", "qr-refresh", "qr-status", "qr-status", "qr-status"}
		if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("portal calls = %v, want one frame refresh at 2.5s between status polls", got)
		}
		wantOffsets := []time.Duration{
			0, time.Second, 2 * time.Second, 2500 * time.Millisecond,
			3 * time.Second, 4 * time.Second, 5 * time.Second,
		}
		checkCallTimes(t, calls, base, wantOffsets)
		if refreshCount != 1 || statusCount != 5 {
			t.Errorf("refresh calls = %d and status calls = %d, want 1 and 5", refreshCount, statusCount)
		}
		if !rt.At.Equal(base.Add(5 * time.Second)) {
			t.Errorf("the attempt ended at offset %v, want 5s", rt.At.Sub(base))
		}
		wantUntil := []time.Duration{2500 * time.Millisecond, 5 * time.Second}
		checkPromptFrames(t, rt.Prompts, base, frames, wantUntil)
	})

	t.Run("equal intervals with status latency", func(t *testing.T) {
		base := testBase(t)
		b := bindOrFail(t, "native", qrConfig())
		rt := newScriptedRuntime(base)

		frames := []string{"SYNTH-FRAME-0", "SYNTH-FRAME-1", "SYNTH-FRAME-2"}
		var calls []recordedCall
		refreshCount, statusCount := 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
			switch key {
			case "qr-init":
				return writeAnswer(out, qrAnswer{Frame: frames[0], RefreshMS: 1000, PollMS: 1000})
			case "qr-refresh":
				refreshCount++
				if refreshCount >= len(frames) {
					return errors.New("test: more refresh calls than scripted frames")
				}
				return writeAnswer(out, qrAnswer{Frame: frames[refreshCount], RefreshMS: 1000, PollMS: 1000})
			case "qr-status":
				statusCount++
				rt.At = rt.At.Add(time.Millisecond)
				return writeAnswer(out, qrAnswer{Done: statusCount >= 3, RefreshMS: 1000, PollMS: 1000})
			default:
				return errors.New("test: unexpected route key")
			}
		}

		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("the QR attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the QR attempt did not return a SessionInJar proof")
		}

		wantKeys := []string{"qr-init", "qr-status", "qr-refresh", "qr-status", "qr-refresh", "qr-status"}
		if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("portal calls = %v, want each tied refresh preserved after a pending status", got)
		}
		wantOffsets := []time.Duration{
			0, time.Second, 1001 * time.Millisecond,
			2001 * time.Millisecond, 2002 * time.Millisecond, 3002 * time.Millisecond,
		}
		checkCallTimes(t, calls, base, wantOffsets)
		if refreshCount != 2 || statusCount != 3 {
			t.Errorf("refresh calls = %d and status calls = %d, want 2 and 3", refreshCount, statusCount)
		}
		if !rt.At.Equal(base.Add(3003 * time.Millisecond)) {
			t.Errorf("the attempt ended at offset %v, want 3003ms", rt.At.Sub(base))
		}
		wantUntil := []time.Duration{
			time.Second, 2001 * time.Millisecond, 3002 * time.Millisecond,
		}
		checkPromptFrames(t, rt.Prompts, base, frames, wantUntil)
	})
}

// TestTieStatusWins makes the status poll and the next frame due at the same
// moment and succeeds: the status poll runs first and no frame is sent after
// success.
func TestTieStatusWins(t *testing.T) {
	base := testBase(t)
	b := bindOrFail(t, "native", qrConfig())
	rt := newScriptedRuntime(base)

	var calls []recordedCall
	refreshCount := 0
	rt.OnJSON = func(key string, in any, out any) error {
		calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
		switch key {
		case "qr-init":
			return writeAnswer(out, qrAnswer{Frame: "SYNTH-FRAME-0", RefreshMS: 1000, PollMS: 3000})
		case "qr-refresh":
			refreshCount++
			return writeAnswer(out, qrAnswer{Frame: "SYNTH-FRESH", RefreshMS: 1000, PollMS: 3000})
		case "qr-status":
			return writeAnswer(out, qrAnswer{Done: true})
		default:
			return errors.New("test: unexpected route key")
		}
	}

	proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
	if err != nil {
		t.Fatalf("the QR attempt failed: %v", err)
	}
	if proof != (authn.Proof{Kind: authn.SessionInJar}) {
		t.Error("the QR attempt did not return a SessionInJar proof")
	}
	wantKeys := []string{"qr-init", "qr-refresh", "qr-refresh", "qr-status"}
	if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
		t.Errorf("portal calls = %v, want the status poll before the tied frame", got)
	}
	if refreshCount != 2 {
		t.Errorf("refresh calls = %d, want 2: the frame due at the tie must be skipped", refreshCount)
	}
	if len(calls) != 4 || calls[3].key != "qr-status" {
		t.Error("the tie at three seconds was not resolved in favour of the status poll")
	}
	if !calls[3].at.Equal(base.Add(3 * time.Second)) {
		t.Errorf("the status poll at the tie happened at offset %v, want 3s", calls[3].at.Sub(base))
	}
	if !rt.At.Equal(base.Add(3 * time.Second)) {
		t.Errorf("the attempt kept waiting after success, ending at offset %v", rt.At.Sub(base))
	}
}

// classicExchange builds the classic Smart-ID exchange used by these tests.
func classicExchange() Exchange {
	return Exchange{
		Init:   "classic-init",
		Status: "classic-status",
		Body: func(phase Phase, in authn.Input) (any, error) {
			body := map[string]string{"id_code": in.IDCode}
			if in.Phone != "" {
				body["phone"] = in.Phone
			}
			return body, nil
		},
		Parse: func(phase Phase, raw []byte) (Step, error) {
			var ans struct {
				Code   string `json:"code"`
				Done   bool   `json:"done"`
				PollMS int    `json:"poll_ms"`
			}
			if err := json.Unmarshal(raw, &ans); err != nil {
				return Step{}, err
			}
			if ans.Done {
				return Step{Result: Authenticated}, nil
			}
			return Step{
				Result:      Pending,
				ControlCode: ans.Code,
				PollEvery:   time.Duration(ans.PollMS) * time.Millisecond,
			}, nil
		},
	}
}

// TestClassicNoPhone confirms that classic Smart-ID sends one push, never
// carries a phone field, fetches the saved inputs once, and shows the valid
// comparison code before the status poll.
func TestClassicNoPhone(t *testing.T) {
	base := testBase(t)
	var seenInputs []authn.Input
	cfg := Config{
		Endpoints: testRoutes("classic-init", "classic-status"),
		Classic: func() Exchange {
			ex := classicExchange()
			inner := ex.Body
			ex.Body = func(phase Phase, in authn.Input) (any, error) {
				seenInputs = append(seenInputs, in)
				return inner(phase, in)
			}
			return ex
		},
	}
	b := bindOrFail(t, "native", cfg)
	rt := newScriptedRuntime(base)
	rt.Input = authn.Input{IDCode: testClassicID, Phone: testClassicPhn}

	var calls []recordedCall
	seenBodyPhone := 0

	initCount, statusCount := 0, 0
	rt.OnJSON = func(key string, in any, out any) error {
		calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
		body, ok := in.(map[string]string)
		if !ok {
			return errors.New("test runtime: classic body is not the typed body")
		}
		if _, has := body["phone"]; has {
			seenBodyPhone++
		}
		switch key {
		case "classic-init":
			initCount++
			return writeAnswer(out, map[string]any{"code": testComparison, "done": false, "poll_ms": 1000})
		case "classic-status":
			statusCount++
			return writeAnswer(out, map[string]any{"done": true})
		default:
			return errors.New("test: unexpected route key")
		}
	}

	proof, err := runAttempt(t, b, authn.MethodSmartIDCode, rt)
	if err != nil {
		t.Fatalf("the classic attempt failed: %v", err)
	}
	if proof != (authn.Proof{Kind: authn.SessionInJar}) {
		t.Error("the classic attempt did not return a SessionInJar proof")
	}
	wantKeys := []string{"classic-init", "classic-status"}
	if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
		t.Errorf("portal calls = %v, want one push then one status poll", got)
	}
	if initCount != 1 {
		t.Errorf("classic sent %d push request(s), want exactly one", initCount)
	}
	if statusCount != 1 {
		t.Errorf("classic sent %d status request(s), want exactly one", statusCount)
	}
	if seenBodyPhone != 0 {
		t.Errorf("classic sent %d phone field(s), want none", seenBodyPhone)
	}
	if len(seenInputs) != 2 {
		t.Fatalf("the body codec saw %d phase(s), want 2", len(seenInputs))
	}
	for i, in := range seenInputs {
		if in.Phone != "" {
			t.Errorf("classic body phase %d received a phone number, want none", i)
		}
		if in.IDCode != testClassicID {
			t.Errorf("classic body phase %d did not receive the saved ID code", i)
		}
	}
	if rt.inputs != 1 {
		t.Errorf("classic fetched saved inputs %d time(s), want once", rt.inputs)
	}
	if len(rt.Prompts) != 1 {
		t.Fatalf("classic showed %d prompt(s), want one comparison prompt", len(rt.Prompts))
	}
	p := rt.Prompts[0]
	if p.Surface != authn.SurfaceCompare || p.ControlCode != testComparison || p.DeviceLink != "" || p.PNGDataURI != "" {
		t.Error("classic did not show the valid comparison code on the comparison surface")
	}
	if !p.FrameUntil.IsZero() {
		t.Error("the classic comparison prompt carries a frame expiry")
	}
}

// mobileConfig builds a Mobile-ID binding whose body records the saved inputs
// it receives and the answer script is supplied by the caller.
func mobileConfig(t *testing.T) (Config, *[]authn.Input) {
	t.Helper()
	var seen []authn.Input
	ex := func() Exchange {
		return Exchange{
			Init:   "mobile-init",
			Status: "mobile-status",
			Body: func(phase Phase, in authn.Input) (any, error) {
				seen = append(seen, in)
				body := map[string]string{"id_code": in.IDCode}
				if in.Phone != "" {
					body["phone"] = in.Phone
				}
				return body, nil
			},
			Parse: func(phase Phase, raw []byte) (Step, error) {
				var ans struct {
					Code   string `json:"code"`
					Done   bool   `json:"done"`
					PollMS int    `json:"poll_ms"`
				}
				if err := json.Unmarshal(raw, &ans); err != nil {
					return Step{}, err
				}
				if ans.Done {
					return Step{Result: Authenticated}, nil
				}
				return Step{
					Result:      Pending,
					ControlCode: ans.Code,
					PollEvery:   time.Duration(ans.PollMS) * time.Millisecond,
				}, nil
			},
		}
	}
	cfg := Config{
		Endpoints: testRoutes("mobile-init", "mobile-status"),
		Mobile:    ex,
	}
	return cfg, &seen
}

// TestMobileNeedsBoth blocks Mobile-ID before any portal request when the
// saved phone or personal code is missing, and sends one push with both saved
// values when they are present.
func TestMobileNeedsBoth(t *testing.T) {
	base := testBase(t)
	for _, tc := range []struct {
		name  string
		input authn.Input
	}{
		{"missing phone", authn.Input{IDCode: testMobileID}},
		{"missing code", authn.Input{Phone: testMobilePhone}},
		{"missing both", authn.Input{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := mobileConfig(t)
			b := bindOrFail(t, "native", cfg)
			rt := newScriptedRuntime(base)
			rt.Input = tc.input
			jsonCalls := 0
			rt.OnJSON = func(key string, in any, out any) error {
				jsonCalls++
				return errors.New("test: no portal request is scripted for incomplete inputs")
			}
			proof, err := runAttempt(t, b, authn.MethodMobileID, rt)
			if err == nil {
				t.Fatal("incomplete Mobile-ID inputs did not fail")
			}
			if proof != (authn.Proof{}) {
				t.Error("incomplete Mobile-ID inputs returned a proof")
			}
			if jsonCalls != 0 {
				t.Errorf("incomplete Mobile-ID inputs sent %d portal request(s), want none", jsonCalls)
			}
			if len(rt.Prompts) != 0 {
				t.Errorf("incomplete Mobile-ID inputs showed %d prompt(s), want none", len(rt.Prompts))
			}
			if rt.inputs != 1 {
				t.Errorf("Mobile-ID fetched saved inputs %d time(s), want once", rt.inputs)
			}
		})
	}

	t.Run("both present", func(t *testing.T) {
		cfg, seen := mobileConfig(t)
		b := bindOrFail(t, "native", cfg)
		rt := newScriptedRuntime(base)
		rt.Input = authn.Input{IDCode: testMobileID, Phone: testMobilePhone}
		var calls []recordedCall
		initCount, statusCount := 0, 0
		phoneSeen := 0
		rt.OnJSON = func(key string, in any, out any) error {
			calls = append(calls, recordedCall{key: key, at: rt.At, body: in})
			if body, ok := in.(map[string]string); ok {
				if _, has := body["phone"]; has {
					phoneSeen++
				}
			}
			switch key {
			case "mobile-init":
				initCount++
				return writeAnswer(out, map[string]any{"code": testComparison, "done": false, "poll_ms": 1000})
			case "mobile-status":
				statusCount++
				return writeAnswer(out, map[string]any{"done": true})
			default:
				return errors.New("test: unexpected route key")
			}
		}
		proof, err := runAttempt(t, b, authn.MethodMobileID, rt)
		if err != nil {
			t.Fatalf("the Mobile-ID attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the Mobile-ID attempt did not return a SessionInJar proof")
		}
		wantKeys := []string{"mobile-init", "mobile-status"}
		if got := callKeys(calls); !reflect.DeepEqual(got, wantKeys) {
			t.Errorf("portal calls = %v, want one push then one status poll", got)
		}
		if initCount != 1 || statusCount != 1 {
			t.Errorf("Mobile-ID sent %d push and %d status request(s), want one of each", initCount, statusCount)
		}
		if len(*seen) != 2 {
			t.Fatalf("the body codec saw %d phase(s), want 2", len(*seen))
		}
		for i, in := range *seen {
			if in.IDCode != testMobileID || in.Phone != testMobilePhone {
				t.Errorf("Mobile-ID body phase %d did not receive both saved inputs", i)
			}
		}
		if phoneSeen != 2 {
			t.Errorf("Mobile-ID sent the phone field in %d body(ies), want 2", phoneSeen)
		}
		if rt.inputs != 1 {
			t.Errorf("Mobile-ID fetched saved inputs %d time(s), want once", rt.inputs)
		}
		if len(rt.Prompts) != 1 || rt.Prompts[0].Surface != authn.SurfaceCompare || rt.Prompts[0].ControlCode != testComparison {
			t.Error("Mobile-ID did not show the valid comparison code once on the comparison surface")
		}
	})
}

// TestTwoBindingsIndependent runs the same configuration for two portals and
// proves that every attempt gets a fresh Exchange: captured exchange state
// from one attempt never leaks into the next portal's init or status body.
func TestTwoBindingsIndependent(t *testing.T) {
	base := testBase(t)
	created := 0
	cfg := Config{
		Endpoints: testRoutes("qr-init", "qr-refresh", "qr-status"),
		QR: func() Exchange {
			created++
			var session string
			return Exchange{
				Init:    "qr-init",
				Refresh: "qr-refresh",
				Status:  "qr-status",
				Body: func(phase Phase, in authn.Input) (any, error) {
					return map[string]string{"session": session}, nil
				},
				Parse: func(phase Phase, raw []byte) (Step, error) {
					var ans struct {
						Session string `json:"session"`
						Done    bool   `json:"done"`
					}
					if err := json.Unmarshal(raw, &ans); err != nil {
						return Step{}, err
					}
					if ans.Done {
						return Step{Result: Authenticated}, nil
					}
					if phase == Init {
						session = ans.Session
					}
					return Step{
						Result:       Pending,
						PNGDataURI:   "SYNTH-FRAME",
						RefreshEvery: time.Second,
						PollEvery:    time.Second,
					}, nil
				},
			}
		},
	}

	first := bindOrFail(t, "portal-one", cfg)
	second := bindOrFail(t, "portal-two", cfg)
	if created != 0 {
		t.Fatalf("Bind created %d exchange(s) before any attempt, want none", created)
	}
	wantOffers := []struct {
		b   authn.Binding
		key string
	}{
		{first, "portal-one"},
		{second, "portal-two"},
	}
	for i, tc := range wantOffers {
		offers := tc.b.Provider.Offers()
		if len(offers) != 1 {
			t.Fatalf("binding %d offers %d method(s), want one QR method", i, len(offers))
		}
		if offers[0].Binding != tc.key || offers[0].Provider != "direct" || offers[0].Method != authn.MethodSmartIDQR {
			t.Errorf("binding %d offers a method that is not its own direct QR offer", i)
		}
	}

	runOne := func(b authn.Binding, expectedSession string) {
		t.Helper()
		rt := newScriptedRuntime(base)
		var sessions []string
		initCount, statusCount := 0, 0
		rt.OnJSON = func(key string, in any, out any) error {
			body, ok := in.(map[string]string)
			if !ok {
				return errors.New("test runtime: exchange body is not the typed body")
			}
			sessions = append(sessions, body["session"])
			switch key {
			case "qr-init":
				initCount++
				return writeAnswer(out, map[string]any{"session": expectedSession, "done": false})
			case "qr-status":
				statusCount++
				return writeAnswer(out, map[string]any{"done": true})
			default:
				return errors.New("test: unexpected route key")
			}
		}
		proof, err := runAttempt(t, b, authn.MethodSmartIDQR, rt)
		if err != nil {
			t.Fatalf("the portal attempt failed: %v", err)
		}
		if proof != (authn.Proof{Kind: authn.SessionInJar}) {
			t.Error("the portal attempt did not return a SessionInJar proof")
		}
		if initCount != 1 || statusCount != 1 {
			t.Errorf("the portal sent %d init and %d status request(s), want one of each", initCount, statusCount)
		}
		if len(sessions) != 2 {
			t.Fatalf("the portal sent %d request(s), want init and status", len(sessions))
		}
		if sessions[0] != "" {
			t.Error("the portal init body carried exchange state from an earlier attempt")
		}
		if sessions[1] != expectedSession {
			t.Error("the portal status body did not carry its own attempt's exchange state")
		}
	}

	runOne(first, "SYNTH-SESSION-ONE")
	if created != 1 {
		t.Errorf("after one attempt the factory was called %d time(s), want once", created)
	}
	runOne(second, "SYNTH-SESSION-TWO")
	runOne(first, "SYNTH-SESSION-THREE")
	if created != 3 {
		t.Errorf("after three attempts the factory was called %d time(s), want 3", created)
	}
}
