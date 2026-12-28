package tara

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// multipartTestNow is the frozen clock of the multipart client tests.
var multipartTestNow = time.Unix(1700000000, 0).UTC()

// newMultipartTestClient builds an agent client for one declared write
// endpoint over tr, without touching a real portal.
func newMultipartTestClient(ep Endpoint, tr http.RoundTripper) *client {
	def := declService{
		name:      "multipart-test",
		title:     "Multipart test portal",
		origin:    "https://multipart.test",
		endpoints: []Endpoint{ep},
	}
	sess := newSession(9, DefaultUserAgent, nil, tr, func() time.Time { return multipartTestNow }, false)
	return &client{
		sess:      sess,
		def:       def,
		agent:     true,
		toolName:  ep.AgentWriteTool,
		toolWrite: true,
		closed:    &atomic.Bool{},
	}
}

// parseSingleJSONPart is the local fake's parser: it accepts exactly one
// multipart/form-data part, named wantName, with type application/json and no
// filename, and returns its bytes.
func parseSingleJSONPart(t *testing.T, r *http.Request, wantName string) []byte {
	t.Helper()
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" {
		t.Fatalf("Content-Type = %q, want multipart/form-data with a boundary", r.Header.Get("Content-Type"))
	}
	boundary := params["boundary"]
	if boundary == "" {
		t.Fatalf("Content-Type %q carries no boundary", r.Header.Get("Content-Type"))
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("reading the multipart body failed: %v", err)
	}
	mr := multipart.NewReader(bytes.NewReader(raw), boundary)
	part, err := mr.NextPart()
	if err != nil {
		t.Fatalf("reading the first multipart part failed: %v", err)
	}
	if got := part.FormName(); got != wantName {
		t.Fatalf("part name = %q, want %q", got, wantName)
	}
	if got := part.FileName(); got != "" {
		t.Fatalf("part filename = %q, want no file", got)
	}
	if got := part.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("part Content-Type = %q, want application/json", got)
	}
	body, err := io.ReadAll(part)
	if err != nil {
		t.Fatalf("reading the JSON part failed: %v", err)
	}
	if _, err := mr.NextPart(); err != io.EOF {
		t.Fatalf("a second multipart part was present (err %v), want exactly one", err)
	}

	// The standard parser must see the same single value and no file.
	parsed, err := http.NewRequest(r.Method, r.URL.String(), bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("building the parsing request failed: %v", err)
	}
	parsed.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	if err := parsed.ParseMultipartForm(1 << 20); err != nil {
		t.Fatalf("ParseMultipartForm failed: %v", err)
	}
	if parsed.MultipartForm == nil {
		t.Fatalf("ParseMultipartForm returned no form")
	}
	if len(parsed.MultipartForm.File) != 0 {
		t.Fatalf("the form carries %d file(s), want none", len(parsed.MultipartForm.File))
	}
	if len(parsed.MultipartForm.Value) != 1 {
		t.Fatalf("the form carries %d field(s), want exactly one", len(parsed.MultipartForm.Value))
	}
	values := parsed.MultipartForm.Value[wantName]
	if len(values) != 1 || values[0] != string(body) {
		t.Fatalf("the parsed %q field does not match the single JSON part", wantName)
	}
	return body
}

func TestValidateMultipartDeclaration(t *testing.T) {
	valid := goodDeclaration()
	valid.endpoints = append(valid.endpoints,
		Endpoint{
			Name: "inquiry", Method: "POST", Path: "/api/inquiry",
			StateChanging: true, AgentWriteTool: "writer",
			MultipartJSONPart: "message",
		},
		Endpoint{
			Name: "reply", Method: "PUT", Path: "/api/reply",
			StateChanging: true, AgentWriteTool: "writer",
			MultipartJSONPart: "reply",
		},
	)
	if err := ValidateService(valid, false); err != nil {
		t.Fatalf("ValidateService() with valid multipart writes returned %v, want nil", err)
	}

	cases := []struct {
		name string
		ep   Endpoint
		want string
	}{
		{
			name: "without a write tool",
			ep: Endpoint{
				Name: "inquiry", Method: "POST", Path: "/api/inquiry",
				StateChanging: true, MultipartJSONPart: "message",
			},
			want: `endpoint "inquiry": multipart body requires a write tool`,
		},
		{
			name: "on a GET write",
			ep: Endpoint{
				Name: "inquiry", Method: "GET", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "writer",
				MultipartJSONPart: "message",
			},
			want: `endpoint "inquiry": multipart body requires POST or PUT`,
		},
		{
			name: "on a DELETE write",
			ep: Endpoint{
				Name: "inquiry", Method: "DELETE", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "writer",
				MultipartJSONPart: "message",
			},
			want: `endpoint "inquiry": multipart body requires POST or PUT`,
		},
		{
			name: "with a space in the part name",
			ep: Endpoint{
				Name: "inquiry", Method: "POST", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "writer",
				MultipartJSONPart: "bad name",
			},
			want: `endpoint "inquiry": multipart part name is not usable`,
		},
		{
			name: "with a quote in the part name",
			ep: Endpoint{
				Name: "inquiry", Method: "POST", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "writer",
				MultipartJSONPart: `bad"name`,
			},
			want: `endpoint "inquiry": multipart part name is not usable`,
		},
		{
			name: "with a newline in the part name",
			ep: Endpoint{
				Name: "inquiry", Method: "POST", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "writer",
				MultipartJSONPart: "bad\r\nname",
			},
			want: `endpoint "inquiry": multipart part name is not usable`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := goodDeclaration()
			def.endpoints = []Endpoint{tc.ep}
			err := ValidateService(def, false)
			if err == nil || err.Error() != "bad_request: "+tc.want {
				t.Fatalf("ValidateService() error = %v, want %q", err, "bad_request: "+tc.want)
			}
		})
	}
}

func TestMultipartWriteSendsOneJSONPart(t *testing.T) {
	const jsonBody = `{"subject":"INVENTED INQUIRY","message":"SYNTHETIC TEXT"}`
	cases := []struct {
		name   string
		method string
		part   string
	}{
		{"new inquiry", "POST", "message"},
		{"reply", "PUT", "reply"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turns := 0
			var sent []byte
			tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				turns++
				if r.Method != tc.method {
					t.Errorf("method = %q, want %q", r.Method, tc.method)
				}
				if r.URL.Path != "/api/inquiry" {
					t.Errorf("path = %q, want /api/inquiry", r.URL.Path)
				}
				if got := r.Header.Get("Origin"); got != "https://multipart.test" {
					t.Errorf("Origin = %q, want the declared origin", got)
				}
				sent = parseSingleJSONPart(t, r, tc.part)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader([]byte(`{"ok":true}`))),
				}, nil
			})
			validatorCalls := 0
			ep := Endpoint{
				Name: "inquiry", Method: tc.method, Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "send_inquiry", SendOrigin: true,
				MultipartJSONPart: tc.part, MaxBody: 1024,
				ValidateBody: func(body []byte) error {
					validatorCalls++
					if !json.Valid(body) {
						return errors.New("synthetic invalid JSON")
					}
					return nil
				},
			}
			if err := ValidateService(declService{
				name: "multipart-test", title: "Multipart test portal",
				origin: "https://multipart.test", endpoints: []Endpoint{ep},
			}, false); err != nil {
				t.Fatalf("ValidateService() returned %v, want nil", err)
			}
			cl := newMultipartTestClient(ep, tr)
			resp, err := cl.Do(context.Background(), Request{Endpoint: "inquiry", Body: []byte(jsonBody)})
			if err != nil {
				t.Fatalf("Do() returned %v, want none", err)
			}
			if resp == nil || resp.Status != http.StatusOK {
				t.Fatalf("Do() status = %v, want 200", resp)
			}
			if turns != 1 {
				t.Fatalf("transport called %d time(s), want 1", turns)
			}
			if validatorCalls != 1 {
				t.Fatalf("ValidateBody called %d time(s), want 1", validatorCalls)
			}
			if string(sent) != jsonBody {
				t.Fatalf("sent JSON part = %q, want the exact body", string(sent))
			}
		})
	}
}

func TestMultipartRefusesBeforeSend(t *testing.T) {
	cases := []struct {
		name           string
		body           []byte
		maxBody        int
		validator      func([]byte) error
		header         http.Header
		wantMsg        string
		validatorCalls int
	}{
		{
			name:    "malformed JSON with no validator",
			body:    []byte(`{"subject":`),
			wantMsg: "bad_request: invalid request body",
		},
		{
			name:    "invalid UTF-8 in a JSON string",
			body:    []byte("{\"subject\":\"bad\xffbyte\"}"),
			wantMsg: "bad_request: invalid request body",
		},
		{
			name:           "validator refusal",
			body:           []byte(`{"subject":"SYNTHETIC"}`),
			validator:      func([]byte) error { return errors.New("synthetic refusal") },
			wantMsg:        "bad_request: invalid request body",
			validatorCalls: 1,
		},
		{
			name:           "malformed JSON accepted by a validator",
			body:           []byte(`{"subject":`),
			validator:      func([]byte) error { return nil },
			wantMsg:        "bad_request: invalid request body",
			validatorCalls: 1,
		},
		{
			name:    "oversized JSON",
			body:    []byte(`{"subject":"` + strings.Repeat("a", 80) + `"}`),
			maxBody: 64,
			wantMsg: "bad_request: request body too large",
		},
		{
			name:    "plugin sets the content type",
			body:    []byte(`{"subject":"SYNTHETIC"}`),
			header:  http.Header{"Content-Type": {"multipart/form-data; boundary=chosen"}},
			wantMsg: "bad_request: header not allowed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			turns := 0
			tr := roundTripFunc(func(*http.Request) (*http.Response, error) {
				turns++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			})
			calls := 0
			validator := tc.validator
			if validator != nil {
				validator = func(body []byte) error {
					calls++
					return tc.validator(body)
				}
			}
			ep := Endpoint{
				Name: "inquiry", Method: "POST", Path: "/api/inquiry",
				StateChanging: true, AgentWriteTool: "send_inquiry",
				MultipartJSONPart: "message", MaxBody: tc.maxBody,
				ValidateBody: validator,
			}
			cl := newMultipartTestClient(ep, tr)
			resp, err := cl.Do(context.Background(), Request{
				Endpoint: "inquiry", Body: tc.body, Header: tc.header,
			})
			if resp != nil {
				t.Fatalf("Do() returned a response with status %d, want none", resp.Status)
			}
			if err == nil || err.Error() != tc.wantMsg {
				t.Fatalf("Do() error = %v, want %q", err, tc.wantMsg)
			}
			if got := CodeOf(err); got != CodeBadRequest {
				t.Fatalf("CodeOf(Do) = %q, want %q", got, CodeBadRequest)
			}
			if turns != 0 {
				t.Fatalf("transport called %d time(s), want 0", turns)
			}
			if calls != tc.validatorCalls {
				t.Fatalf("ValidateBody called %d time(s), want %d", calls, tc.validatorCalls)
			}
		})
	}
}

func TestMultipartUnclearResultNotRepeated(t *testing.T) {
	turns := 0
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		turns++
		_ = parseSingleJSONPart(t, r, "message")
		return nil, errors.New("connection reset")
	})
	ep := Endpoint{
		Name: "inquiry", Method: "POST", Path: "/api/inquiry",
		StateChanging: true, AgentWriteTool: "send_inquiry",
		MultipartJSONPart: "message",
	}
	cl := newMultipartTestClient(ep, tr)
	resp, err := cl.Do(context.Background(), Request{
		Endpoint: "inquiry", Body: []byte(`{"subject":"SYNTHETIC"}`),
	})
	if resp != nil {
		t.Fatalf("Do() returned a response with status %d, want none", resp.Status)
	}
	if err == nil || err.Error() != "delivery_unknown: delivery unknown, check the conversation before sending again" {
		t.Fatalf("Do() error = %v, want the fixed delivery_unknown error", err)
	}
	if got := CodeOf(err); got != CodeDeliveryUnknown {
		t.Fatalf("CodeOf(Do) = %q, want %q", got, CodeDeliveryUnknown)
	}
	if turns != 1 {
		t.Fatalf("the multipart write was dispatched %d time(s), want exactly 1", turns)
	}
}

func TestNonMultipartEndpointKeepsRawBodyAndContentType(t *testing.T) {
	const rawBody = `{"subject":"SYNTHETIC"}`
	turns := 0
	var sent []byte
	var contentType string
	tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		turns++
		contentType = r.Header.Get("Content-Type")
		var err error
		sent, err = io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("reading the raw body failed: %v", err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{}`))),
		}, nil
	})
	ep := Endpoint{
		Name: "inquiry", Method: "POST", Path: "/api/inquiry",
		StateChanging: true, AgentWriteTool: "send_inquiry",
	}
	cl := newMultipartTestClient(ep, tr)
	_, err := cl.Do(context.Background(), Request{
		Endpoint: "inquiry",
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     []byte(rawBody),
	})
	if err != nil {
		t.Fatalf("Do() error = %v, want none", err)
	}
	if turns != 1 {
		t.Fatalf("transport called %d time(s), want 1", turns)
	}
	if string(sent) != rawBody {
		t.Fatalf("sent body = %q, want the raw body unchanged", string(sent))
	}
	if contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
}
