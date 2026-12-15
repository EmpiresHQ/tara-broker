package fines

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// newToolClient is the agent-mode fake the core hands a tool handler.
func newToolClient(t *testing.T) *taratest.FakeClient {
	t.Helper()
	svc := newTestService()
	requireDeclared(t, svc)
	return taratest.NewFakeClient(svc, true)
}

// testdata returns the contents of a file in services/fines/testdata.
func testdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("cannot read testdata/%s", name)
	}
	return string(data)
}

// toolNamed returns the tool the plugin offers under name.
func toolNamed(t *testing.T, name string) service.Tool {
	t.Helper()
	for _, tool := range newTestService().Tools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("the plugin offers no tool named %q", name)
	return service.Tool{}
}

// callTool runs the named tool of op.
func callTool(t *testing.T, op *tara.Op, name, args string) (any, error) {
	t.Helper()
	return toolNamed(t, name).Handler(context.Background(), op, json.RawMessage(args))
}

// jsonText marshals v the way the wire sees it.
func jsonText(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("a test value does not marshal to JSON (%T)", err)
	}
	return string(encoded)
}

// decodeJSON decodes one JSON value without rounding numbers.
func decodeJSON(t *testing.T, text string) any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		t.Fatalf("a test value is not JSON")
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("a test value is not exactly one JSON value")
	}
	return value
}

// requireJSON fails unless got decodes to the same value as want. Neither side
// is printed: a result may carry a personal code.
func requireJSON(t *testing.T, what string, got any, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want the expected JSON", what)
	}
	encoded := jsonText(t, got)
	if !reflect.DeepEqual(decodeJSON(t, encoded), decodeJSON(t, want)) {
		t.Errorf("%s does not match the expected JSON", what)
	}
}

// requireJSONText fails unless got marshals to exactly want, byte for byte.
// Neither side is printed: a result may carry a personal code.
func requireJSONText(t *testing.T, what string, got any, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want the expected JSON", what)
	}
	if encoded := jsonText(t, got); encoded != want {
		t.Errorf("%s does not match the expected JSON byte for byte", what)
	}
}

// requireJSONObject fails unless got is a map with the expected keys. It is
// used to assert exact keys without printing the values.
func requireJSONObject(t *testing.T, what string, got any, wantKeys ...string) {
	t.Helper()
	encoded := jsonText(t, got)
	value, ok := decodeJSON(t, encoded).(map[string]any)
	if !ok {
		t.Fatalf("%s is not a JSON object", what)
	}
	if len(value) != len(wantKeys) {
		t.Errorf("%s has %d keys, want %d", what, len(value), len(wantKeys))
	}
	for _, key := range wantKeys {
		if _, present := value[key]; !present {
			t.Errorf("%s has no key %q", what, key)
		}
	}
}

func TestWhoami(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fines", 200, testdata(t, "fines.empty.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "whoami", "")
	if err != nil {
		t.Fatalf("whoami returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSONText(t, "whoami", got,
		`{"personal_code":"`+testSubjectCode+`","name":"`+testSubjectName+`"}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("whoami made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "fines" {
		t.Errorf("whoami asked for %q, want %q", reqs[0].Endpoint, "fines")
	}
	requireAccept(t, "whoami", reqs[0], "application/json")
	requireNoContentType(t, "whoami", reqs[0])
	requireNoQuery(t, "whoami", reqs[0])
}

func TestFinesEmpty(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fines", 200, testdata(t, "fines.empty.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fines", "")
	if err != nil {
		t.Fatalf("fines returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSONText(t, "fines", got,
		`{"status":"OK_NO_DATA","note":"Hoiatustrahvid puuduvad",`+
			`"person":{"code":"`+testSubjectCode+`","name":"`+testSubjectName+`","fines":[]},`+
			`"companies":[]}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("fines made %d request(s), want 1", len(reqs))
	}
	if reqs[0].Endpoint != "fines" {
		t.Errorf("fines asked for %q, want %q", reqs[0].Endpoint, "fines")
	}
	requireAccept(t, "fines", reqs[0], "application/json")
	requireNoContentType(t, "fines", reqs[0])
	requireNoQuery(t, "fines", reqs[0])
}

func TestFinesWithPersonAndCompany(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fines", 200, testdata(t, "fines.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fines", "")
	if err != nil {
		t.Fatalf("fines returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSONText(t, "fines", got,
		`{"status":"OK","note":"1 hoiatustrahv",`+
			`"person":{"code":"`+testSubjectCode+`","name":"`+testSubjectName+`","fines":[`+
			`{"trahviteateNr":"1234567890","trahvKinnitamiseAeg":"2026-11-02T10:15:00",`+
			`"trahvStaatusEnum":"TASUMATA","rikkumiseLiikEnum":"KIIRUS",`+
			`"juhtumiAeg":"2026-10-30T08:12:00","juhtumAsukoht":"Tallinn, Pärnu mnt",`+
			`"kiirusMoodetudFormaaditud":"72 km/h",`+
			`"kiirusYletatudVahemaltFormaaditud":"22 km/h",`+
			`"kiirusLubatudFormaaditud":"50 km/h","trahvisummaFormaaditud":"40 EUR",`+
			`"soidukRegRiik":"EST","soidukRegNr":"123ABC",`+
			`"markMudel":"Näidismark Näidismudel","pdfFileExist":true,`+
			`"bdocFileExist":true,"paymentEnabled":true}]},`+
			`"companies":[{"code":"12345678","name":"Näidis OÜ","legal_form":"OÜ","fines":[`+
			`{"trahviteateNr":"2234567890","trahvKinnitamiseAeg":"2026-11-03T11:30:00",`+
			`"trahvStaatusEnum":"KATTESAAMATA","rikkumiseLiikEnum":"FOOR",`+
			`"juhtumiAeg":"2026-11-01T16:45:00","juhtumAsukoht":"Tartu, Riia tn",`+
			`"kiirusMoodetudFormaaditud":null,`+
			`"kiirusYletatudVahemaltFormaaditud":null,`+
			`"kiirusLubatudFormaaditud":null,"trahvisummaFormaaditud":"80 EUR",`+
			`"soidukRegRiik":"EST","soidukRegNr":"123ABC",`+
			`"markMudel":"Näidismark Näidismudel","pdfFileExist":true,`+
			`"bdocFileExist":false,"paymentEnabled":false}]}]}`)
}

func TestFinesWithoutSession(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fines", 500, `{"detail":"`+testMarker+`"}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fines", "")
	if !errors.Is(err, tara.ErrMaybeExpired) {
		t.Fatalf("fines() error = %v, want tara.ErrMaybeExpired", err)
	}
	if err.Error() != "" && strings.Contains(err.Error(), testMarker) {
		t.Errorf("fines error text carries the response body")
	}
	if got != nil {
		t.Errorf("fines returned a result together with an error")
	}
	if code := tara.CodeOf(err); code != tara.CodeUpstream {
		t.Errorf("fines error code = %q, want %q", code, tara.CodeUpstream)
	}
}

func TestFineByNumber(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fine", 200, testdata(t, "fine.json"))

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fine", `{"number":"1234567890"}`)
	if err != nil {
		t.Fatalf("fine returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSONText(t, "fine", got,
		`{"confirmed":"","fine":{"trahviteateNr":"1234567890",`+
			`"trahvKinnitamiseAeg":"2026-11-02T10:15:00","trahvStaatusEnum":"TASUMATA",`+
			`"rikkumiseLiikEnum":"KIIRUS","juhtumiAeg":"2026-10-30T08:12:00",`+
			`"juhtumAsukoht":"Tallinn, Pärnu mnt","kiirusMoodetudFormaaditud":"72 km/h",`+
			`"kiirusYletatudVahemaltFormaaditud":"22 km/h",`+
			`"kiirusLubatudFormaaditud":"50 km/h","trahvisummaFormaaditud":"40 EUR",`+
			`"soidukRegRiik":"EST","soidukRegNr":"123ABC",`+
			`"markMudel":"Näidismark Näidismudel","pdfFileExist":true,`+
			`"bdocFileExist":true,"paymentEnabled":true}}`)

	reqs := fc.Requests()
	if len(reqs) != 1 {
		t.Fatalf("fine made %d request(s), want 1", len(reqs))
	}
	req := reqs[0]
	if req.Endpoint != "fine" {
		t.Errorf("fine asked for %q, want %q", req.Endpoint, "fine")
	}
	if got := req.PathArgs["nr"]; got != "1234567890" {
		t.Errorf("fine path argument nr = %q, want %q", got, "1234567890")
	}
	requireAccept(t, "fine", req, "application/json")
	requireNoContentType(t, "fine", req)
	if len(req.Body) != 0 {
		t.Errorf("fine sent a request body, want none")
	}
	for _, r := range reqs {
		if r.Endpoint == "received" || r.Endpoint == "noted" {
			t.Errorf("an opened fine sent a PUT")
		}
	}
}

// confirmCase runs the fine tool on the given fixture and checks the PUT.
func confirmCase(t *testing.T, fixture, number, putEndpoint, wantConfirmed string, putBody string) {
	t.Helper()
	fc := newToolClient(t)
	fc.On("fine", 200, testdata(t, fixture))
	fc.On(putEndpoint, 200, putBody)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fine", `{"number":"`+number+`"}`)
	if err != nil {
		t.Fatalf("fine returned an error (code %q)", tara.CodeOf(err))
	}
	requireJSONObject(t, "fine", got, "confirmed", "fine")

	reqs := fc.Requests()
	if len(reqs) != 2 {
		t.Fatalf("fine made %d request(s), want 2", len(reqs))
	}
	if reqs[0].Endpoint != "fine" {
		t.Errorf("fine request 0 asked for %q, want %q", reqs[0].Endpoint, "fine")
	}
	if got := reqs[0].PathArgs["nr"]; got != number {
		t.Errorf("fine path argument nr = %q, want %q", got, number)
	}
	put := reqs[1]
	if put.Endpoint != putEndpoint {
		t.Errorf("fine request 1 asked for %q, want %q", put.Endpoint, putEndpoint)
	}
	wantBody := `{"trahviteateNr":"` + number + `"}`
	if got := string(put.Body); got != wantBody {
		t.Errorf("PUT body = %q, want %q", got, wantBody)
	}
	requireAccept(t, "PUT "+putEndpoint, put, "application/json")
	if got := put.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("PUT %s Content-Type = %q, want %q", putEndpoint, got, "application/json")
	}
	// The answer's fine is the PUT answer's data, not the GET data.
	want := `{"confirmed":"` + wantConfirmed + `","fine":` + putData(t, putBody) + `}`
	requireJSONText(t, "fine", got, want)
}

// putData extracts the data object of a PUT answer body.
func putData(t *testing.T, body string) string {
	t.Helper()
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil || len(envelope.Data) == 0 {
		t.Fatalf("the test PUT answer has no usable data object")
	}
	return string(envelope.Data)
}

func TestFineConfirmsReceived(t *testing.T) {
	putBody := `{"valid":true,"msg":null,"data":{"trahviteateNr":"3234567890",` +
		`"trahvStaatusEnum":"TASUMATA","pdfFileExist":true}}`
	confirmCase(t, "fine.unopened.json", "3234567890", "received", "received", putBody)
}

func TestFineConfirmsReceivedOnNotAccepted(t *testing.T) {
	putBody := `{"valid":true,"msg":null,"data":{"trahviteateNr":"4234567890",` +
		`"trahvStaatusEnum":"TASUMATA","paymentEnabled":true}}`
	confirmCase(t, "fine.not-accepted.json", "4234567890", "received", "received", putBody)

	t.Run("reason in data responseValidationEnum", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("fine", 200, `{"valid":false,"msg":null,`+
			`"data":{"responseValidationEnum":"OK_NOT_ACCEPTED","trahviteateNr":"4234567891"}}`)
		fc.On("received", 200, putBody)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "fine", `{"number":"4234567890"}`)
		if err != nil {
			t.Fatalf("fine returned an error (code %q)", tara.CodeOf(err))
		}
		requireJSONObject(t, "fine", got, "confirmed", "fine")
		reqs := fc.Requests()
		if len(reqs) != 2 || reqs[1].Endpoint != "received" {
			t.Errorf("fine did not send exactly one PUT to received")
		}
	})
}

func TestFineNotesOverdue(t *testing.T) {
	putBody := `{"valid":true,"msg":null,"data":{"trahviteateNr":"5234567890",` +
		`"trahvStaatusEnum":"JOUSTUNUD_KINNITATUD","paymentEnabled":true}}`
	confirmCase(t, "fine.overdue.json", "5234567890", "noted", "noted", putBody)
}

// TestFineMalformedValidNoPut checks that an answer without a usable valid
// field is an unreadable answer and never triggers a confirmation PUT.
func TestFineMalformedValidNoPut(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{
			name: "missing valid with OK_NOT_ACCEPTED",
			body: `{"msg":"OK_NOT_ACCEPTED",` +
				`"data":{"responseValidationEnum":"OK_NOT_ACCEPTED",` +
				`"trahvStaatusEnum":"KATTESAAMATA"}}`,
		},
		{
			name: "null valid with OK_NOT_ACCEPTED",
			body: `{"valid":null,"msg":"OK_NOT_ACCEPTED",` +
				`"data":{"responseValidationEnum":"OK_NOT_ACCEPTED",` +
				`"trahvStaatusEnum":"KATTESAAMATA"}}`,
		},
		{
			name: "missing valid with unopened status",
			body: `{"data":{"trahvStaatusEnum":"KATTESAAMATA"}}`,
		},
		{
			name: "null valid with unopened status",
			body: `{"valid":null,"data":{"trahvStaatusEnum":"KATTESAAMATA"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("fine", 200, tc.body)
			fc.On("received", 200, `{"valid":true,"data":{"trahviteateNr":"1"}}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "fine", `{"number":"8234567890"}`)
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("fine error code = %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("fine error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("fine returned a result together with an error")
			}
			reqs := fc.Requests()
			if len(reqs) != 1 || reqs[0].Endpoint != "fine" {
				t.Errorf("fine sent %d request(s), want 1 GET to fine and no PUT", len(reqs))
			}
		})
	}

	t.Run("malformed PUT answer", func(t *testing.T) {
		fc := newToolClient(t)
		fc.On("fine", 200, testdata(t, "fine.unopened.json"))
		fc.On("received", 200, `{"data":{"trahviteateNr":"3234567890",`+
			`"trahvStaatusEnum":"TASUMATA"}}`)

		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		got, err := callTool(t, op, "fine", `{"number":"3234567890"}`)
		if tara.CodeOf(err) != tara.CodeUpstream {
			t.Fatalf("fine error code = %q, want %q", tara.CodeOf(err), tara.CodeUpstream)
		}
		if want := "upstream_failure: unreadable answer"; err.Error() != want {
			t.Errorf("fine error text = %q, want %q", err.Error(), want)
		}
		if got != nil {
			t.Errorf("fine returned a result together with an error")
		}
		if reqs := fc.Requests(); len(reqs) != 2 || reqs[1].Endpoint != "received" {
			t.Errorf("fine did not send exactly one confirmation PUT")
		}
	})
}

// TestFineRefusedUnknownEnumIsGeneric checks that only documented refusal
// enum words reach an error message; a personal code or an arbitrary uppercase
// string in msg becomes the generic refusal.
func TestFineRefusedUnknownEnumIsGeneric(t *testing.T) {
	for _, name := range []string{"personal code in msg", "uppercase secret in msg"} {
		t.Run(name, func(t *testing.T) {
			msg := testSubjectCode
			if name == "uppercase secret in msg" {
				msg = testMarker
			}
			fc := newToolClient(t)
			fc.On("fine", 200, `{"valid":false,"msg":"`+msg+`","data":null}`)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "fine", `{"number":"9234567890"}`)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("fine error code = %q, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if want := "bad_request: the portal refused this fine"; err.Error() != want {
				t.Errorf("fine error text is not the generic refusal")
			}
			if strings.Contains(err.Error(), msg) {
				t.Errorf("fine error text carries the refusal text")
			}
			if got != nil {
				t.Errorf("fine returned a result together with an error")
			}
			if reqs := fc.Requests(); len(reqs) != 1 {
				t.Errorf("fine sent %d request(s), want 1 GET and no PUT", len(reqs))
			}
		})
	}
}

func TestFineRefused(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fine", 200, `{"valid":false,"msg":"FORBIDDEN",`+
		`"data":{"responseValidationEnum":"FORBIDDEN","detail":"`+testMarker+`"}}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fine", `{"number":"6234567890"}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("fine error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: the portal refused this fine: FORBIDDEN"; err.Error() != want {
		t.Errorf("fine error text = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), testMarker) {
		t.Errorf("fine error text carries the response body")
	}
	if got != nil {
		t.Errorf("fine returned a result together with an error")
	}
	reqs := fc.Requests()
	if len(reqs) != 1 || reqs[0].Endpoint != "fine" {
		t.Errorf("fine made %d request(s), want 1 GET to fine", len(reqs))
	}
}

func TestFineBadNumber(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{name: "missing", args: `{}`},
		{name: "empty", args: `{"number":""}`},
		{name: "too long", args: `{"number":"` + strings.Repeat("1", 41) + `"}`},
		{name: "space", args: `{"number":"123 456"}`},
		{name: "slash", args: `{"number":"123/456"}`},
		{name: "dot", args: `{"number":"123.456"}`},
		{name: "non ascii letter", args: `{"number":"123ä"}`},
		{name: "wrong type", args: `{"number":123}`},
		{name: "unknown argument", args: `{"number":"123","zz_unknown":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "fine", tc.args)
			if tara.CodeOf(err) != tara.CodeBadRequest {
				t.Fatalf("fine error code = %q, want %q",
					tara.CodeOf(err), tara.CodeBadRequest)
			}
			if got != nil {
				t.Errorf("fine returned a result together with an error")
			}
			if n := len(fc.Requests()); n != 0 {
				t.Errorf("fine sent %d request(s), want 0", n)
			}
			if n := len(fc.Refused()); n != 0 {
				t.Errorf("fine attempted %d refused request(s), want 0", n)
			}
		})
	}

	t.Run("forty characters is allowed", func(t *testing.T) {
		number := strings.Repeat("1", 40)
		fc := newToolClient(t)
		fc.On("fine", 200, testdata(t, "fine.json"))
		op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
		if _, err := callTool(t, op, "fine", `{"number":"`+number+`"}`); err != nil {
			t.Fatalf("fine refused a 40-character number (code %q)", tara.CodeOf(err))
		}
	})
}

// TestFinesMalformedList checks that a malformed list answer becomes an
// unreadable answer instead of a successful result with empty or numeric data.
func TestFinesMalformedList(t *testing.T) {
	group := `{"adressaatNimetus":"` + testSubjectName + `",` +
		`"adresaatKood":"` + testSubjectCode + `",` +
		`"adressaatNimi":"` + testSubjectName + `",` +
		`"juriidilineVormEnum":"ERA","info":"Hoiatustrahvid puuduvad",` +
		`"trahvidList":[]}`
	typical := `{"valid":true,"msg":null,"data":{`
	cases := []struct {
		name string
		body string
	}{
		{
			name: "missing response status",
			body: typical + `"eraTrahvidGrupp":` + group +
				`,"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "missing person group",
			body: typical + `"responseValidationEnum":"OK","jurTrahvidGruppList":[]}}`,
		},
		{
			name: "empty person object",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":{},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "missing companies array",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` + group + `}}`,
		},
		{
			name: "null companies array",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` + group +
				`,"jurTrahvidGruppList":null}}`,
		},
		{
			name: "company entry is not an object",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` + group +
				`,"jurTrahvidGruppList":[1]}}`,
		},
		{
			name: "missing fines array",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` +
				`{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `",` +
				`"adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"x"},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "null fines array",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` +
				`{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `",` +
				`"adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"x","trahvidList":null},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "numeric fine entry",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` +
				`{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `",` +
				`"adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"x","trahvidList":[1]},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "null fine entry",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` +
				`{"adressaatNimetus":"` + testSubjectName + `",` +
				`"adresaatKood":"` + testSubjectCode + `",` +
				`"adressaatNimi":"` + testSubjectName + `",` +
				`"juriidilineVormEnum":"ERA","info":"x","trahvidList":[null]},` +
				`"jurTrahvidGruppList":[]}}`,
		},
		{
			name: "empty company object",
			body: typical + `"responseValidationEnum":"OK","eraTrahvidGrupp":` + group +
				`,"jurTrahvidGruppList":[{}]}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fc := newToolClient(t)
			fc.On("fines", 200, tc.body)

			op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
			got, err := callTool(t, op, "fines", "")
			if tara.CodeOf(err) != tara.CodeUpstream {
				t.Fatalf("fines error code = %q, want %q",
					tara.CodeOf(err), tara.CodeUpstream)
			}
			if want := "upstream_failure: unreadable answer"; err.Error() != want {
				t.Errorf("fines error text = %q, want %q", err.Error(), want)
			}
			if got != nil {
				t.Errorf("fines returned a result together with an error")
			}
		})
	}
}

func TestFineUnknown(t *testing.T) {
	fc := newToolClient(t)
	fc.On("fine", 404, `{"detail":"`+testMarker+`"}`)

	op := taratest.NewOp(fc, testSubjectActor(), testPrincipalActor())
	got, err := callTool(t, op, "fine", `{"number":"7234567890"}`)
	if tara.CodeOf(err) != tara.CodeBadRequest {
		t.Fatalf("fine error code = %q, want %q", tara.CodeOf(err), tara.CodeBadRequest)
	}
	if want := "bad_request: unknown fine number"; err.Error() != want {
		t.Errorf("fine error text = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), testMarker) {
		t.Errorf("fine error text carries the response body")
	}
	if got != nil {
		t.Errorf("fine returned a result together with an error")
	}
	if n := len(fc.Requests()); n != 1 {
		t.Errorf("fine sent %d request(s), want 1", n)
	}
}
