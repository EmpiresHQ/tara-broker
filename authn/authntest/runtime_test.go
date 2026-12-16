package authntest

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/authn"
)

// marker stands for any sensitive material scripted into a run (a token, a
// personal code, a body): a failure message must never repeat it, and
// quietError asserts its absence.
const marker = "MARKER-do-not-echo"

// testNow is the fixed start of the fake clock.
var testNow = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

func quietError(t *testing.T, label string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: want an error, got nil", label)
		return
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("%s: the failure message echoes scripted material: %s", label, err)
	}
}

func TestNowReadsAt(t *testing.T) {
	rt := &Runtime{At: testNow}
	if !rt.Now().Equal(testNow) {
		t.Errorf("Now() = %v, want the scripted At", rt.Now())
	}
	rt2 := &Runtime{}
	if !rt2.Now().IsZero() {
		t.Errorf("an unscripted Now() = %v, want the zero time", rt2.Now())
	}
}

func TestWaitAdvancesAt(t *testing.T) {
	rt := &Runtime{At: testNow}
	ctx := context.Background()

	if err := rt.Wait(ctx, 90*time.Second); err != nil {
		t.Fatalf("Wait: unexpected error %v", err)
	}
	want := testNow.Add(90 * time.Second)
	if !rt.At.Equal(want) {
		t.Errorf("After Wait(90s) At = %v, want %v", rt.At, want)
	}
	if !rt.Now().Equal(want) {
		t.Errorf("Now() does not read the advanced At")
	}

	// A zero wait is allowed (it fires at once) and moves nothing.
	before := rt.At
	if err := rt.Wait(ctx, 0); err != nil {
		t.Fatalf("Wait(0): unexpected error %v", err)
	}
	if !rt.At.Equal(before) {
		t.Errorf("Wait(0) moved the clock: At = %v, want %v", rt.At, before)
	}

	// A negative wait is refused and moves nothing.
	if err := rt.Wait(ctx, -time.Second); err == nil {
		t.Error("Wait(-1s): want an error, got nil")
	}
	if !rt.At.Equal(before) {
		t.Errorf("a refused Wait moved the clock: At = %v, want %v", rt.At, before)
	}

	// A cancelled attempt waits for nothing.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := rt.Wait(canceled, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait with a cancelled context: err = %v, want context.Canceled", err)
	}
	if !rt.At.Equal(before) {
		t.Errorf("a cancelled Wait moved the clock: At = %v, want %v", rt.At, before)
	}
}

// A nil context is not a cancelled attempt, but it must be refused the same
// way: an error from the runtime, never a callback, never a panic.
func TestNilContextRefused(t *testing.T) {
	var ctx context.Context // a nil context is exactly what must be refused.
	rt := &Runtime{At: testNow, OnRequest: func(authn.Request) (authn.Reply, error) {
		t.Error("a nil context must never reach a scripted callback")
		return authn.Reply{}, nil
	}}

	if err := rt.JSON(ctx, "key", nil, nil); err == nil {
		t.Error("JSON with a nil context: want an error, got nil")
	}
	if err := rt.Wait(ctx, 0); err == nil {
		t.Error("Wait with a nil context: want an error, got nil")
	}
	if _, err := rt.Inputs(ctx); err == nil {
		t.Error("Inputs with a nil context: want an error, got nil")
	}
	if _, err := rt.Browser(ctx, authn.BrowserLaunch{Origin: "https://example.invalid"}); err == nil {
		t.Error("Browser with a nil context: want an error, got nil")
	}
	if _, err := rt.Request(ctx, authn.Request{URL: "https://example.invalid"}); err == nil {
		t.Error("Request with a nil context: want an error, got nil")
	}
	if _, err := rt.CardProof(ctx, marker); err == nil {
		t.Error("CardProof with a nil context: want an error, got nil")
	}
	if len(rt.Requests) != 0 {
		t.Errorf("a nil-context attempt recorded %d requests, want 0", len(rt.Requests))
	}
}

func TestCancelledContextOnEveryMethod(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rt := &Runtime{
		At:    testNow,
		Input: authn.Input{IDCode: marker},
		OnRequest: func(authn.Request) (authn.Reply, error) {
			t.Error("a cancelled attempt must never reach a scripted callback")
			return authn.Reply{}, nil
		},
		OnJSON: func(string, any, any) error {
			t.Error("a cancelled attempt must never reach a scripted callback")
			return nil
		},
		OnBrowser: func(authn.BrowserLaunch) (authn.BrowserResult, error) {
			t.Error("a cancelled attempt must never reach a scripted callback")
			return authn.BrowserResult{}, nil
		},
		OnCard: func(string) (authn.WebEIDToken, error) {
			t.Error("a cancelled attempt must never reach a scripted callback")
			return authn.WebEIDToken{}, nil
		},
	}

	if err := rt.JSON(ctx, "key", nil, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("JSON: err = %v, want context.Canceled", err)
	}
	if err := rt.Wait(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait: err = %v, want context.Canceled", err)
	}
	if in, err := rt.Inputs(ctx); !errors.Is(err, context.Canceled) || in != (authn.Input{}) {
		t.Errorf("Inputs: got (%+v, %v), want the zero Input and context.Canceled", in, err)
	}
	if _, err := rt.Browser(ctx, authn.BrowserLaunch{Origin: "https://example.invalid"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Browser: err = %v, want context.Canceled", err)
	}
	if _, err := rt.Request(ctx, authn.Request{Route: "r", URL: "https://example.invalid"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Request: err = %v, want context.Canceled", err)
	}
	if _, err := rt.CardProof(ctx, marker); !errors.Is(err, context.Canceled) {
		t.Errorf("CardProof: err = %v, want context.Canceled", err)
	}
	if len(rt.Requests) != 0 || rt.At != testNow {
		t.Errorf("a cancelled attempt left traces: %d requests, At moved to %v", len(rt.Requests), rt.At)
	}
}

func TestUnscriptedOperationsFailQuietly(t *testing.T) {
	rt := &Runtime{At: testNow}
	ctx := context.Background()

	if err := rt.JSON(ctx, "some-key", marker, new(string)); err == nil {
		t.Error("JSON without OnJSON: want an error, got nil")
	} else {
		quietError(t, "JSON", err)
	}

	q := authn.Request{
		Route: "qr-poll",
		URL:   "https://example.invalid/x?sessionToken=" + marker,
		Body:  []byte("_csrf=" + marker),
	}
	if _, err := rt.Request(ctx, q); err == nil {
		t.Error("Request without OnRequest: want an error, got nil")
	} else {
		quietError(t, "Request", err)
	}
	// The attempt itself is recorded even though nothing answered it: a
	// test must see that the provider sent a request at all.
	if len(rt.Requests) != 1 || rt.Requests[0].Route != "qr-poll" {
		t.Errorf("the attempted request was not recorded: %+v", rt.Requests)
	}

	if _, err := rt.Browser(ctx, authn.BrowserLaunch{Origin: "https://example.invalid"}); err == nil {
		t.Error("Browser without OnBrowser: want an error, got nil")
	} else {
		quietError(t, "Browser", err)
	}
	if _, err := rt.CardProof(ctx, marker); err == nil {
		t.Error("CardProof without OnCard: want an error, got nil")
	} else {
		quietError(t, "CardProof", err)
	}
}

func TestInvalidRequestRefused(t *testing.T) {
	rt := &Runtime{At: testNow}
	ctx := context.Background()
	if _, err := rt.Request(ctx, authn.Request{}); err == nil {
		t.Error("Request without a route and without a URL: want an error, got nil")
	}
	if len(rt.Requests) != 0 {
		t.Errorf("a malformed request was recorded: %+v", rt.Requests)
	}
	if err := rt.JSON(ctx, "", nil, nil); err == nil {
		t.Error("JSON without a route key: want an error, got nil")
	}
}

func TestInputsReturnsScriptedInput(t *testing.T) {
	rt := &Runtime{At: testNow, Input: authn.Input{IDCode: marker, Phone: "+37255555555"}}
	in, err := rt.Inputs(context.Background())
	if err != nil {
		t.Fatalf("Inputs: unexpected error %v", err)
	}
	if in != rt.Input {
		t.Errorf("Inputs answered with a different Input")
	}
}

func TestJSONForwardsKeyInputOutput(t *testing.T) {
	var gotKey string
	var gotIn any
	out := new(string)
	rt := &Runtime{At: testNow, OnJSON: func(key string, in, o any) error {
		gotKey, gotIn = key, in
		if p, ok := o.(*string); ok {
			*p = "answered"
		}
		return nil
	}}
	if err := rt.JSON(context.Background(), "token-info", "in-"+marker, out); err != nil {
		t.Fatalf("JSON: unexpected error %v", err)
	}
	if gotKey != "token-info" {
		t.Errorf("JSON key = %q, want %q", gotKey, "token-info")
	}
	if s, ok := gotIn.(string); !ok || !strings.HasPrefix(s, "in-") {
		t.Error("JSON did not forward the input value")
	}
	if *out != "answered" {
		t.Errorf("JSON did not let the callback fill the output: got %q", *out)
	}

	// The callback's own error passes through unchanged.
	sentinel := errors.New("scripted failure")
	rt.OnJSON = func(string, any, any) error { return sentinel }
	if err := rt.JSON(context.Background(), "k", nil, nil); !errors.Is(err, sentinel) {
		t.Errorf("JSON error = %v, want the scripted error", err)
	}
}

func TestPromptValidation(t *testing.T) {
	rt := &Runtime{At: testNow}

	good := authn.Prompt{Surface: authn.SurfaceQRLink, DeviceLink: "https://example.invalid/" + marker}
	if err := rt.Show(good); err != nil {
		t.Fatalf("Show of a qr-link prompt: unexpected error %v", err)
	}
	if len(rt.Prompts) != 1 || rt.Prompts[0] != good {
		t.Errorf("the shown prompt was not recorded: %+v", rt.Prompts)
	}

	bad := []struct {
		label string
		p     authn.Prompt
	}{
		{"no surface", authn.Prompt{}},
		{"link without a link", authn.Prompt{Surface: authn.SurfaceQRLink}},
		{"picture without a picture", authn.Prompt{Surface: authn.SurfaceQRPNG}},
		{"compare without a code", authn.Prompt{Surface: authn.SurfaceCompare}},
		{"link and picture together", authn.Prompt{
			Surface: authn.SurfaceQRLink, DeviceLink: "d-" + marker, PNGDataURI: "p-" + marker}},
		{"a widget is not shown by Show", authn.Prompt{Surface: authn.SurfaceWidget}},
		{"an unknown surface", authn.Prompt{Surface: authn.Surface("nope"), DeviceLink: "d"}},
	}
	for _, tc := range bad {
		err := rt.Show(tc.p)
		if err == nil {
			t.Errorf("Show(%s): want an error, got nil", tc.label)
			continue
		}
		quietError(t, "Show("+tc.label+")", err)
	}
	if len(rt.Prompts) != 1 {
		t.Errorf("refused prompts changed the record: %d prompts, want 1", len(rt.Prompts))
	}
}

func TestPromptRecorderBounded(t *testing.T) {
	rt := &Runtime{At: testNow}
	for i := 0; i < maxPrompts; i++ {
		p := authn.Prompt{Surface: authn.SurfaceQRLink, DeviceLink: "https://example.invalid/link"}
		if err := rt.Show(p); err != nil {
			t.Fatalf("Show %d: unexpected error %v", i, err)
		}
	}
	err := rt.Show(authn.Prompt{Surface: authn.SurfaceQRLink, DeviceLink: "https://example.invalid/one-more"})
	if err == nil {
		t.Fatalf("Show past the bound: want an error, got nil")
	}
	quietError(t, "Show past the bound", err)
	if len(rt.Prompts) != maxPrompts {
		t.Errorf("the recorder holds %d prompts, want the bound %d", len(rt.Prompts), maxPrompts)
	}
}

func TestRequestRecordingKeepsOrder(t *testing.T) {
	rt := &Runtime{At: testNow, OnRequest: func(q authn.Request) (authn.Reply, error) {
		return authn.Reply{Status: 200, URL: q.URL}, nil
	}}
	ctx := context.Background()
	for _, url := range []string{"https://a.example/1", "https://a.example/2", "https://a.example/3"} {
		if _, err := rt.Request(ctx, authn.Request{URL: url, Follow: true}); err != nil {
			t.Fatalf("Request %s: unexpected error %v", url, err)
		}
	}
	if len(rt.Requests) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(rt.Requests))
	}
	for i, want := range []string{"/1", "/2", "/3"} {
		u, err := url.Parse(rt.Requests[i].URL)
		if err != nil || u.Path != want {
			t.Errorf("request %d: path mismatch, want %s", i, want)
		}
		if !rt.Requests[i].Follow {
			t.Errorf("request %d: Follow was not recorded", i)
		}
	}
}
