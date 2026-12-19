package eesti

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// testDefaultNow is the fixed clock of the date tests: in Europe/Tallinn it is
// 2026-01-01 00:30, so "today" is 2026-01-01 while the UTC date is still
// 2025-12-31.
var testDefaultNow = time.Date(2025, 12, 31, 22, 30, 0, 0, time.UTC)

// trackerOp builds the Op of a tracker tool call with the given clock.
func trackerOp(fc *taratest.FakeClient, now time.Time) *tara.Op {
	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	op.Now = now
	return op
}

// defaultTrackerResponses configures the three endpoints a default data_use
// call reads.
func defaultTrackerResponses(t *testing.T, fc *taratest.FakeClient) {
	t.Helper()
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("data_systems", 200, taratest.Testdata(t, "data_systems.json"))
	fc.On("usages", 200, taratest.Testdata(t, "usages.json"))
}

func TestRegisters(t *testing.T) {
	fc := newToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("data_systems", 200, taratest.Testdata(t, "data_systems.json"))

	op := trackerOp(fc, testDefaultNow)
	got, err := callTool(t, op, "registers", "")
	if err != nil {
		t.Fatalf("registers returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "registers", got,
		`{"registers":[`+
			`{"code":"rr","name":"Population Register","available":true},`+
			`{"code":"liiklusregister","name":"Traffic Register","available":true},`+
			`{"code":"kinnistusraamat","name":"Land Register","available":true},`+
			`{"code":"haigekassa","name":"Health Insurance Fund","available":false},`+
			`{"code":"emta","name":"Tax and Customs Board","available":true}]}`)

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("registers made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" {
		t.Errorf("registers request 0 asked for %q, want %q", reqs[0].Endpoint, "userinfo")
	}
	if reqs[1].Endpoint != "data_systems" {
		t.Errorf("registers request 1 asked for %q, want %q", reqs[1].Endpoint, "data_systems")
	}
	for i, req := range reqs {
		taratest.RequireAccept(t, "registers request "+strconv.Itoa(i), req, "application/json")
		taratest.RequireNoQuery(t, "registers request "+strconv.Itoa(i), req)
		requireNoBody(t, "registers request "+strconv.Itoa(i), req)
	}
}

func TestDataUseDefaults(t *testing.T) {
	fc := newToolClient(t)
	defaultTrackerResponses(t, fc)

	op := trackerOp(fc, testDefaultNow)
	got, err := callTool(t, op, "data_use", "")
	if err != nil {
		t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "data_use", got,
		`{"items":[`+
			`{"time":"2026-01-01T00:05:00","receiver":"Maksu- ja Tolliamet","register":"emta",`+
			`"register_name":"Tax and Customs Board","action":"Inspect"},`+
			`{"time":"2025-12-20T11:00:00","receiver":"Kinnistusraamat","register":"kinnistusraamat",`+
			`"register_name":"Land Register","action":"Query"},`+
			`{"time":"2025-11-15T10:30:00","receiver":"Politsei- ja Piirivalveamet","register":"rr",`+
			`"register_name":"Population Register","action":"View"},`+
			`{"time":"2025-10-03T09:00:00","receiver":"Border Day","register":"emta",`+
			`"register_name":"Tax and Customs Board","action":"Check"}],`+
			`"total":4,"failed_registers":["kinnistusraamat"],`+
			`"partial_registers":["liiklusregister"]}`)

	reqs := fc.Requests()
	if len(reqs) != 3 {
		t.Fatalf("data_use made %d request(s), want 3", len(reqs))
	}
	wantEndpoints := []string{"userinfo", "data_systems", "usages"}
	for i, want := range wantEndpoints {
		if reqs[i].Endpoint != want {
			t.Errorf("data_use request %d asked for %q, want %q", i, reqs[i].Endpoint, want)
		}
		taratest.RequireAccept(t, "data_use "+want, reqs[i], "application/json")
		requireNoBody(t, "data_use "+want, reqs[i])
	}
	if len(reqs[1].Query) != 0 {
		t.Errorf("data_systems sent %d query parameter(s), want none", len(reqs[1].Query))
	}
	usages := reqs[2]
	if len(usages.Query) != 1 {
		t.Fatalf("usages sent %d query parameter(s), want 1", len(usages.Query))
	}
	const wantCodes = "rr,liiklusregister,kinnistusraamat,emta"
	if got := usages.Query.Get("dataSystemCodes"); got != wantCodes {
		t.Errorf("usages dataSystemCodes = %q, want %q", got, wantCodes)
	}
}

func TestDataUsePeriodAndLimit(t *testing.T) {
	fc := newToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("usages", 200, taratest.Testdata(t, "usages.selected.json"))

	op := trackerOp(fc, testDefaultNow)
	got, err := callTool(t, op, "data_use",
		`{"registers":["rr","emta"],"from":"2025-11-01","to":"2026-01-31","limit":2}`)
	if err != nil {
		t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "data_use", got,
		`{"items":[`+
			`{"time":"2026-01-31T12:00:00","receiver":"Politsei- ja Piirivalveamet","register":"rr",`+
			`"register_name":"","action":"View"},`+
			`{"time":"2026-01-01T00:05:00","receiver":"Maksu- ja Tolliamet","register":"emta",`+
			`"register_name":"","action":"Inspect"}],`+
			`"total":3,"failed_registers":[],"partial_registers":[]}`)

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("data_use made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" || reqs[1].Endpoint != "usages" {
		t.Errorf("data_use asked for %q and %q, want userinfo and usages",
			reqs[0].Endpoint, reqs[1].Endpoint)
	}
	if len(reqs[1].Query) != 1 {
		t.Fatalf("usages sent %d query parameter(s), want 1", len(reqs[1].Query))
	}
	if got := reqs[1].Query.Get("dataSystemCodes"); got != "rr,emta" {
		t.Errorf("usages dataSystemCodes = %q, want %q", got, "rr,emta")
	}
}

func TestDataUseExcludeReceiver(t *testing.T) {
	cases := []struct {
		name      string
		exclude   string
		wantItems string
		wantTotal int
	}{
		{
			name:    "lowercase excludes a mixed-case receiver",
			exclude: "maksu",
			wantItems: `{"time":"2025-12-20T11:00:00","receiver":"Kinnistusraamat",` +
				`"register":"kinnistusraamat","register_name":"Land Register","action":"Query"},` +
				`{"time":"2025-11-15T10:30:00","receiver":"Politsei- ja Piirivalveamet",` +
				`"register":"rr","register_name":"Population Register","action":"View"},` +
				`{"time":"2025-10-03T09:00:00","receiver":"Border Day","register":"emta",` +
				`"register_name":"Tax and Customs Board","action":"Check"}`,
			wantTotal: 3,
		},
		{
			name:    "uppercase excludes a mixed-case receiver",
			exclude: "POLITSEI",
			wantItems: `{"time":"2026-01-01T00:05:00","receiver":"Maksu- ja Tolliamet",` +
				`"register":"emta","register_name":"Tax and Customs Board","action":"Inspect"},` +
				`{"time":"2025-12-20T11:00:00","receiver":"Kinnistusraamat",` +
				`"register":"kinnistusraamat","register_name":"Land Register","action":"Query"},` +
				`{"time":"2025-10-03T09:00:00","receiver":"Border Day","register":"emta",` +
				`"register_name":"Tax and Customs Board","action":"Check"}`,
			wantTotal: 3,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			defaultTrackerResponses(t, fc)

			op := trackerOp(fc, testDefaultNow)
			got, err := callTool(t, op, "data_use",
				`{"exclude_receiver":"`+tc.exclude+`"}`)
			if err != nil {
				t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
			}
			want := `{"items":[` + tc.wantItems + `],"total":` +
				strconv.Itoa(tc.wantTotal) +
				`,"failed_registers":["kinnistusraamat"],` +
				`"partial_registers":["liiklusregister"]}`
			taratest.RequireJSON(t, "data_use", got, want)
		})
	}
}

func TestDataUseGivenRegisters(t *testing.T) {
	fc := newToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("usages", 200, taratest.Testdata(t, "usages.selected.json"))

	op := trackerOp(fc, testDefaultNow)
	got, err := callTool(t, op, "data_use",
		`{"registers":["rr","emta"],"from":"2026-01-01","to":"2026-01-31"}`)
	if err != nil {
		t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
	}
	taratest.RequireJSON(t, "data_use", got,
		`{"items":[`+
			`{"time":"2026-01-31T12:00:00","receiver":"Politsei- ja Piirivalveamet","register":"rr",`+
			`"register_name":"","action":"View"},`+
			`{"time":"2026-01-01T00:05:00","receiver":"Maksu- ja Tolliamet","register":"emta",`+
			`"register_name":"","action":"Inspect"}],`+
			`"total":2,"failed_registers":[],"partial_registers":[]}`)

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("data_use made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "userinfo" {
		t.Errorf("data_use request 0 asked for %q, want %q", reqs[0].Endpoint, "userinfo")
	}
	if reqs[1].Endpoint != "usages" {
		t.Errorf("data_use request 1 asked for %q, want %q", reqs[1].Endpoint, "usages")
	}
	for _, req := range reqs {
		if req.Endpoint == "data_systems" {
			t.Errorf("data_use read data_systems although registers were given")
		}
	}
	if len(reqs[1].Query) != 1 {
		t.Fatalf("usages sent %d query parameter(s), want 1", len(reqs[1].Query))
	}
	if got := reqs[1].Query.Get("dataSystemCodes"); got != "rr,emta" {
		t.Errorf("usages dataSystemCodes = %q, want %q", got, "rr,emta")
	}
}

func TestDataUseBadArguments(t *testing.T) {
	regs41 := make([]string, 41)
	regs40 := make([]string, 40)
	for i := range regs41 {
		if i < len(regs40) {
			regs40[i] = "r" + strconv.Itoa(i)
		}
		regs41[i] = "r" + strconv.Itoa(i)
	}
	tooLong := strings.Repeat("a", 81)

	cases := []struct {
		name string
		args string
	}{
		{name: "registers is not an array", args: `{"registers":"rr"}`},
		{name: "register is not a string", args: `{"registers":[1]}`},
		{name: "register empty", args: `{"registers":[""]}`},
		{name: "register uppercase", args: `{"registers":["RR"]}`},
		{name: "register hyphen", args: `{"registers":["rr-x"]}`},
		{name: "register space", args: `{"registers":["rr x"]}`},
		{name: "register too long", args: mustJSON(t, map[string]any{"registers": []string{tooLong}})},
		{name: "too many registers", args: mustJSON(t, map[string]any{"registers": regs41})},
		{name: "from malformed", args: `{"from":"2026-1-1"}`},
		{name: "from empty", args: `{"from":""}`},
		{name: "from impossible date", args: `{"from":"2026-02-30"}`},
		{name: "to malformed", args: `{"to":"20260101"}`},
		{name: "to empty", args: `{"to":""}`},
		{name: "to impossible date", args: `{"to":"2026-13-01"}`},
		{name: "from after to", args: `{"from":"2026-01-02","to":"2026-01-01"}`},
		{name: "limit zero", args: `{"limit":0}`},
		{name: "limit negative", args: `{"limit":-5}`},
		{name: "limit too large", args: `{"limit":1001}`},
		{name: "limit not an integer", args: `{"limit":"5"}`},
		{name: "limit fractional", args: `{"limit":1.5}`},
		{name: "unknown argument", args: `{"zz_unknown":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := trackerOp(fc, testDefaultNow)
			got, err := callTool(t, op, "data_use", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("data_use error code = %q, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("data_use returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("data_use sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("data_use attempted %d refused request(s), want 0", n)
			}
		})
	}

	t.Run("forty registers are allowed", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("usages", 200, taratest.Testdata(t, "usages.selected.json"))

		args := mustJSON(t, map[string]any{
			"registers": regs40,
			"from":      "2026-01-01",
			"to":        "2026-01-31",
			"limit":     1,
		})
		op := trackerOp(fc, testDefaultNow)
		if _, err := callTool(t, op, "data_use", args); err != nil {
			t.Fatalf("data_use refused forty registers (code %q)", tara.CodeOf(err))
		}
		reqs := fc.Requests()
		if len(reqs) != 2 {
			t.Fatalf("data_use made %d request(s), want 2", len(reqs))
		}
		want := strings.Join(regs40, ",")
		if got := reqs[1].Query.Get("dataSystemCodes"); got != want {
			t.Errorf("usages dataSystemCodes does not hold the forty registers")
		}
	})
}

func TestDataUseFailedRegisters(t *testing.T) {
	t.Run("names the failed and partial registers", func(t *testing.T) {
		fc := newToolClient(t)
		defaultTrackerResponses(t, fc)

		op := trackerOp(fc, testDefaultNow)
		got, err := callTool(t, op, "data_use", "")
		if err != nil {
			t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("data_use result does not marshal to JSON")
		}
		var decoded struct {
			Items            []json.RawMessage `json:"items"`
			Total            int               `json:"total"`
			FailedRegisters  []string          `json:"failed_registers"`
			PartialRegisters []string          `json:"partial_registers"`
		}
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("data_use result is not the expected JSON object")
		}
		if len(decoded.Items) != 4 || decoded.Total != 4 {
			t.Errorf("data_use returned %d item(s) with total %d, want 4 and 4",
				len(decoded.Items), decoded.Total)
		}
		if !reflect.DeepEqual(decoded.FailedRegisters, []string{"kinnistusraamat"}) {
			t.Errorf("failed_registers = %v, want [kinnistusraamat]", decoded.FailedRegisters)
		}
		if !reflect.DeepEqual(decoded.PartialRegisters, []string{"liiklusregister"}) {
			t.Errorf("partial_registers = %v, want [liiklusregister]", decoded.PartialRegisters)
		}
	})

	t.Run("empty lists are arrays", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
		fc.On("usages", 200, taratest.Testdata(t, "usages.selected.json"))

		op := trackerOp(fc, testDefaultNow)
		got, err := callTool(t, op, "data_use",
			`{"registers":["rr"],"from":"2026-06-01","to":"2026-06-02"}`)
		if err != nil {
			t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
		}
		taratest.RequireJSON(t, "data_use", got,
			`{"items":[],"total":0,"failed_registers":[],"partial_registers":[]}`)
	})
}

// TestDataUseNullReceiver is the live shape: one row of many has
// "receiver": null. The row is kept with an empty receiver and the rest of the
// answer is not lost.
func TestDataUseNullReceiver(t *testing.T) {
	fc := newToolClient(t)
	fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
	fc.On("usages", 200,
		`{"findUsageResponses":[`+
			`{"logTime":"2026-06-01T10:00:00","receiver":null,"infoSystemCode":"rr","action":"View"},`+
			`{"logTime":"2026-06-01T11:00:00.123","receiver":"Agency","infoSystemCode":"rr","action":"View"}],`+
			`"failedResponseDataSystems":[],"partiallyLoadedSystems":[]}`)
	op := trackerOp(fc, testDefaultNow)
	got, err := callTool(t, op, "data_use", `{"registers":["rr"],"from":"2026-06-01","to":"2026-06-02"}`)
	if err != nil {
		t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
	}
	encoded, _ := json.Marshal(got)
	var decoded struct {
		Items []struct {
			Receiver string `json:"receiver"`
		} `json:"items"`
	}
	if err := json.Unmarshal(encoded, &decoded); err != nil || len(decoded.Items) != 2 {
		t.Fatalf("data_use returned %s, want both rows", encoded)
	}
	if decoded.Items[0].Receiver != "Agency" || decoded.Items[1].Receiver != "" {
		t.Errorf("receivers = %q, %q; want the named one first and the null one empty",
			decoded.Items[0].Receiver, decoded.Items[1].Receiver)
	}
}

func TestDataUseExpired(t *testing.T) {
	usagesArgs := `{"registers":["rr","emta"],"from":"2026-01-01","to":"2026-01-31"}`
	cases := []struct {
		name       string
		args       string
		setup      func(*taratest.FakeClient)
		wantMaybe  bool // true: ErrMaybeExpired; false: upstream failure
		wantEvents int
	}{
		{
			name:       "userinfo 400 is maybe expired",
			setup:      func(fc *taratest.FakeClient) { fc.On("userinfo", 400, "") },
			wantMaybe:  true,
			wantEvents: 1,
		},
		{
			name:       "userinfo 403 is maybe expired",
			setup:      func(fc *taratest.FakeClient) { fc.On("userinfo", 403, "") },
			wantMaybe:  true,
			wantEvents: 1,
		},
		{
			name: "data_systems 401 is maybe expired",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 401, `{"detail":"`+testMarker+`"}`)
			},
			wantMaybe:  true,
			wantEvents: 2,
		},
		{
			name: "data_systems 403 is maybe expired",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 403, `{"detail":"`+testMarker+`"}`)
			},
			wantMaybe:  true,
			wantEvents: 2,
		},
		{
			name: "data_systems 400 is upstream",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 400, `{"detail":"`+testMarker+`"}`)
			},
			wantEvents: 2,
		},
		{
			name: "data_systems 500 is upstream",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 500, `{"detail":"`+testMarker+`"}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages 401 is maybe expired",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 401, `{"detail":"`+testMarker+`"}`)
			},
			wantMaybe:  true,
			wantEvents: 2,
		},
		{
			name: "usages 403 is maybe expired",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 403, `{"detail":"`+testMarker+`"}`)
			},
			wantMaybe:  true,
			wantEvents: 2,
		},
		{
			name: "usages 400 is upstream",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 400, `{"detail":"`+testMarker+`"}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages 500 is upstream",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 500, `{"detail":"`+testMarker+`"}`)
			},
			wantEvents: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			tc.setup(fc)
			args := tc.args
			if args == "" {
				args = usagesArgs
			}
			if strings.Contains(tc.name, "data_systems") {
				args = ""
			}

			op := trackerOp(fc, testDefaultNow)
			got, err := callTool(t, op, "data_use", args)
			if err == nil {
				t.Fatalf("data_use returned no error")
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("data_use error text carries the portal body")
			}
			if got != nil {
				t.Errorf("data_use returned a result together with an error")
			}
			if tc.wantMaybe {
				if !errors.Is(err, tara.ErrMaybeExpired) {
					t.Errorf("data_use error is not tara.ErrMaybeExpired (code %q)",
						tara.CodeOf(err))
				}
			} else {
				if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) {
					t.Errorf("data_use treated an upstream status as an expired session")
				}
				if code := tara.CodeOf(err); code != tara.CodeUpstream {
					t.Errorf("data_use error code = %q, want %q", code, tara.CodeUpstream)
				}
			}
			if n := len(fc.Requests()); n != tc.wantEvents {
				t.Errorf("data_use made %d request(s), want %d", n, tc.wantEvents)
			}
		})
	}
}

func TestCorrelationIdIsAUUIDAndFresh(t *testing.T) {
	fc := newToolClient(t)
	defaultTrackerResponses(t, fc)

	op := trackerOp(fc, testDefaultNow)
	if _, err := callTool(t, op, "data_use", ""); err != nil {
		t.Fatalf("data_use returned an error (code %q)", tara.CodeOf(err))
	}
	if _, err := callTool(t, op, "registers", ""); err != nil {
		t.Fatalf("registers returned an error (code %q)", tara.CodeOf(err))
	}

	uuidV4 := regexp.MustCompile(
		`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := make(map[string]bool)
	counts := make(map[string]int)
	for _, req := range fc.Requests() {
		switch req.Endpoint {
		case "data_systems", "usages":
			counts[req.Endpoint]++
			id := req.Header.Get("X-Correlation-Id")
			if id == "" {
				t.Errorf("%s request carries no X-Correlation-Id", req.Endpoint)
				continue
			}
			if !uuidV4.MatchString(id) {
				t.Errorf("%s X-Correlation-Id is not a version 4 UUID", req.Endpoint)
			}
			if seen[id] {
				t.Errorf("%s X-Correlation-Id was reused", req.Endpoint)
			}
			seen[id] = true
			if got := req.Header.Get("Accept-Language"); got != "" {
				t.Errorf("%s request sets Accept-Language = %q, want none", req.Endpoint, got)
			}
			taratest.RequireAccept(t, req.Endpoint, req, "application/json")
		case "userinfo":
			if got := req.Header.Get("X-Correlation-Id"); got != "" {
				t.Errorf("userinfo request carries an X-Correlation-Id, want none")
			}
		}
	}
	if counts["data_systems"] != 2 || counts["usages"] != 1 {
		t.Errorf("made %d data_systems and %d usages request(s), want 2 and 1",
			counts["data_systems"], counts["usages"])
	}
	if len(seen) != 3 {
		t.Errorf("saw %d distinct correlation id(s), want 3", len(seen))
	}
}

// TestTrackerUnreadableAnswer checks that an Andmejalgija answer that is not
// the expected JSON is an upstream failure that never carries the body.
func TestTrackerUnreadableAnswer(t *testing.T) {
	usagesArgs := `{"registers":["rr","emta"],"from":"2026-01-01","to":"2026-01-31"}`
	cases := []struct {
		name       string
		args       string
		setup      func(*taratest.FakeClient)
		wantEvents int
	}{
		{
			name: "data_systems is not json",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 200, testMarker)
			},
			wantEvents: 2,
		},
		{
			name: "data_systems is an object",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 200, `{"key":"rr"}`)
			},
			wantEvents: 2,
		},
		{
			name: "data_systems register without key",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 200, `[{"enValue":"`+testMarker+`","available":true}]`)
			},
			wantEvents: 2,
		},
		{
			name: "data_systems register without available",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 200, `[{"key":"rr","enValue":"`+testMarker+`"}]`)
			},
			wantEvents: 2,
		},
		{
			name: "data_systems register with null available",
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("data_systems", 200,
					`[{"key":"rr","enValue":"`+testMarker+`","available":null}]`)
			},
			wantEvents: 2,
		},
		{
			name: "usages is not json",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200, testMarker)
			},
			wantEvents: 2,
		},
		{
			name: "usages has no rows array",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200, `{"failedResponseDataSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages row has a bad log time",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[{"logTime":"`+testMarker+`",`+
						`"receiver":"Agency","infoSystemCode":"rr","action":"View"}],`+
						`"failedResponseDataSystems":[],"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages has no failed list",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[],"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages has no partial list",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[],"failedResponseDataSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages has a null failed list",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[],"failedResponseDataSystems":null,`+
						`"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages row is timestamp only",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[{"logTime":"2026-01-05T10:00:00"}],`+
						`"failedResponseDataSystems":[],"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages row has no register",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[{"logTime":"2026-01-05T10:00:00",`+
						`"receiver":"Agency","action":"View"}],`+
						`"failedResponseDataSystems":[],"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
		{
			name: "usages row has no action",
			args: usagesArgs,
			setup: func(fc *taratest.FakeClient) {
				fc.On("userinfo", 200, taratest.Testdata(t, "userinfo.json"))
				fc.On("usages", 200,
					`{"findUsageResponses":[{"logTime":"2026-01-05T10:00:00",`+
						`"receiver":"Agency","infoSystemCode":"rr"}],`+
						`"failedResponseDataSystems":[],"partiallyLoadedSystems":[]}`)
			},
			wantEvents: 2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			tc.setup(fc)

			op := trackerOp(fc, testDefaultNow)
			got, err := callTool(t, op, "data_use", tc.args)
			if err == nil {
				t.Fatalf("data_use returned no error")
			}
			if strings.Contains(err.Error(), testMarker) {
				t.Errorf("data_use error text carries the portal body")
			}
			if errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired) {
				t.Errorf("data_use treated an unreadable answer as an expired session")
			}
			if code := tara.CodeOf(err); code != tara.CodeUpstream {
				t.Errorf("data_use error code = %q, want %q", code, tara.CodeUpstream)
			}
			if got != nil {
				t.Errorf("data_use returned a result together with an error")
			}
			if n := len(fc.Requests()); n != tc.wantEvents {
				t.Errorf("data_use made %d request(s), want %d", n, tc.wantEvents)
			}
		})
	}
}
