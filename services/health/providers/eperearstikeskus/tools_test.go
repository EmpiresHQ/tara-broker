package eperearstikeskus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

func contextBodyWith(t *testing.T, mutate func(map[string]json.RawMessage)) []byte {
	t.Helper()
	top := contextFixtureTop(t, "self")
	mutate(top)
	return marshalJSON(t, top)
}

func TestDoctor(t *testing.T) {
	svc := newService("")
	owner := tara.Actor{ID: testOwnerCode, Name: testOwnerName, Kind: "person", Relation: "SELF"}
	tool, ok := service.FindTool(svc.Tools(), "doctor")
	if !ok {
		t.Fatal("doctor tool is not registered")
	}
	if tool.Write || string(tool.InputSchema) != service.NoArguments {
		t.Fatal("doctor tool is not a closed read-only tool")
	}

	t.Run("fresh verified context projects only the doctor target", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "self")}
		op := &tara.Op{Client: c, Subject: owner, Principal: owner}
		result, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("doctor returned an error: %v", err)
		}
		requireContextRequest(t, c)

		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal("doctor result does not marshal")
		}
		var got map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal("doctor result is not a JSON object")
		}
		want := map[string]any{
			"gpId":         "600001",
			"name":         "Test Doctor",
			"profession":   "Test profession",
			"speciality":   "Test speciality",
			"registerId":   "700001",
			"registerCode": "TST001",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("doctor projection = %v, want %v", got, want)
		}
		text := string(raw)
		for _, marker := range []string{
			"39001010000", "D99999", testOwnerCode, `"500001"`, `"500101"`,
			"test-jsession", "test-session", "test-auth-session",
			"employeeCode", "personalCode", "jSessionId", `"person"`, `"gp"`, `"register"`,
		} {
			if strings.Contains(text, marker) {
				t.Fatalf("doctor projection carried forbidden value or key %q", marker)
			}
		}
	})

	t.Run("arguments are refused before any request", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "self")}
		op := &tara.Op{Client: c, Subject: owner, Principal: owner}
		got, err := tool.Handler(context.Background(), op, json.RawMessage(`{"extra":true}`))
		if err == nil || tara.CodeOf(err) != tara.CodeBadRequest {
			t.Fatal("doctor accepted an unknown argument")
		}
		if got != nil {
			t.Fatal("doctor returned a result for invalid arguments")
		}
		if len(c.requests) != 0 {
			t.Fatal("invalid arguments reached the portal")
		}
	})

	t.Run("a different subject is refused after the fresh context read", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "self")}
		other := tara.Actor{ID: "00000000002", Kind: "person", Relation: "SELF"}
		op := &tara.Op{Client: c, Subject: other, Principal: other}
		got, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
		if err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatal("doctor accepted a subject the context does not prove")
		}
		if got != nil {
			t.Fatal("doctor returned a result for another subject")
		}
		if len(c.requests) != 1 || c.requests[0].Endpoint != contextEndpoint {
			t.Fatal("doctor did not check a fresh context once")
		}
		if strings.Contains(err.Error(), testOwnerCode) || strings.Contains(err.Error(), "00000000002") {
			t.Fatal("doctor error carried a personal code")
		}
	})

	t.Run("a different principal is refused before any request", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "self")}
		principal := tara.Actor{ID: "00000000002", Kind: "person", Relation: "SELF"}
		op := &tara.Op{Client: c, Subject: owner, Principal: principal}
		got, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
		if err == nil || tara.CodeOf(err) != tara.CodeResourceDenied {
			t.Fatal("doctor accepted a mismatched principal")
		}
		if got != nil || len(c.requests) != 0 {
			t.Fatal("mismatched principal reached the portal")
		}
	})

	t.Run("terms must be accepted before the doctor is read", func(t *testing.T) {
		c := &scriptedClient{status: http.StatusOK, body: contextFixture(t, "terms_missing")}
		op := &tara.Op{Client: c, Subject: owner, Principal: owner}
		got, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
		if err == nil || !errors.Is(err, errTermsNotAccepted) {
			t.Fatal("doctor read a context whose terms are not accepted")
		}
		if got != nil {
			t.Fatal("doctor returned data without accepted terms")
		}
	})

	t.Run("a missing doctor is not guessed", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(map[string]json.RawMessage)
		}{
			{"null gp", func(top map[string]json.RawMessage) { top["gp"] = json.RawMessage("null") }},
			{"null register", func(top map[string]json.RawMessage) { top["register"] = json.RawMessage("null") }},
		} {
			c := &scriptedClient{status: http.StatusOK, body: contextBodyWith(t, tc.mutate)}
			op := &tara.Op{Client: c, Subject: owner, Principal: owner}
			got, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
			if err == nil || !errors.Is(err, errNoDoctor) {
				t.Errorf("%s: doctor error = %v, want fixed missing-doctor error", tc.name, err)
			}
			if got != nil {
				t.Errorf("%s: doctor returned a guessed result", tc.name)
			}
			if len(c.requests) != 1 {
				t.Errorf("%s: doctor made %d context read(s), want 1", tc.name, len(c.requests))
			}
		}
	})

	t.Run("a blank doctor display name is refused", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(map[string]json.RawMessage)
		}{
			{"absent names", func(person map[string]json.RawMessage) {
				delete(person, "firstName")
				delete(person, "lastName")
			}},
			{"null names", func(person map[string]json.RawMessage) {
				person["firstName"] = json.RawMessage("null")
				person["lastName"] = json.RawMessage("null")
			}},
			{"whitespace names", func(person map[string]json.RawMessage) {
				person["firstName"] = json.RawMessage(`"   "`)
				person["lastName"] = json.RawMessage(`"  "`)
			}},
		} {
			body := contextBodyWith(t, func(top map[string]json.RawMessage) {
				var gp map[string]json.RawMessage
				if err := json.Unmarshal(top["gp"], &gp); err != nil {
					t.Fatal("gp fixture is malformed")
				}
				var person map[string]json.RawMessage
				if err := json.Unmarshal(gp["person"], &person); err != nil {
					t.Fatal("gp.person fixture is malformed")
				}
				tc.mutate(person)
				gp["person"] = marshalJSON(t, person)
				top["gp"] = marshalJSON(t, gp)
			})
			c := &scriptedClient{status: http.StatusOK, body: body}
			op := &tara.Op{Client: c, Subject: owner, Principal: owner}
			got, err := tool.Handler(context.Background(), op, json.RawMessage(`{}`))
			if err == nil || !errors.Is(err, errUnreadableAnswer) {
				t.Errorf("%s: doctor error = %v, want fixed malformed-context error", tc.name, err)
			}
			if got != nil {
				t.Errorf("%s: doctor returned an incomplete target", tc.name)
			}
			if len(c.requests) != 1 {
				t.Errorf("%s: doctor made %d context read(s), want 1", tc.name, len(c.requests))
			}
		}
	})
}

func TestConversationsToolDeclaration(t *testing.T) {
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), "conversations")
	if !ok {
		t.Fatal("conversations tool is not registered")
	}
	if tool.Write || len(tool.OutputSchema) == 0 || tool.Handler == nil {
		t.Fatal("conversations is not a closed read-only tool with an output schema")
	}
	var input map[string]any
	if err := json.Unmarshal(tool.InputSchema, &input); err != nil {
		t.Fatal("conversations input schema is not JSON")
	}
	if input["additionalProperties"] != false {
		t.Fatal("conversations input schema is not closed")
	}
	props, ok := input["properties"].(map[string]any)
	if !ok || len(props) != 3 {
		t.Fatal("conversations input schema does not name inbox, limit and offset only")
	}
	for _, name := range []string{"inbox", "limit", "offset"} {
		if _, ok := props[name]; !ok {
			t.Errorf("conversations input schema lacks %s", name)
		}
	}
}

func TestConversationToolDeclaration(t *testing.T) {
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), "conversation")
	if !ok {
		t.Fatal("conversation tool is not registered")
	}
	if tool.Write || len(tool.OutputSchema) == 0 || tool.Handler == nil {
		t.Fatal("conversation is not a closed read-only tool with an output schema")
	}
	if !strings.Contains(tool.Description, "active patient platform") ||
		!strings.Contains(tool.Description, "threadComplete") {
		t.Fatal("conversation description does not state platform coverage and thread completeness")
	}
	var input map[string]any
	if err := json.Unmarshal(tool.InputSchema, &input); err != nil {
		t.Fatal("conversation input schema is not JSON")
	}
	if input["additionalProperties"] != false {
		t.Fatal("conversation input schema is not closed")
	}
	props, ok := input["properties"].(map[string]any)
	if !ok || len(props) != 3 {
		t.Fatal("conversation input schema does not name thread_id, limit and offset only")
	}
	for _, name := range []string{"thread_id", "limit", "offset"} {
		if _, ok := props[name]; !ok {
			t.Errorf("conversation input schema lacks %s", name)
		}
	}
	required, ok := input["required"].([]any)
	if !ok || len(required) != 1 || required[0] != "thread_id" {
		t.Fatal("conversation input schema does not require thread_id only")
	}
	var output map[string]any
	if err := json.Unmarshal(tool.OutputSchema, &output); err != nil {
		t.Fatal("conversation output schema is not JSON")
	}
	outRequired, ok := output["required"].([]any)
	if !ok {
		t.Fatal("conversation output schema has no required list")
	}
	found := false
	for _, value := range outRequired {
		if value == "threadComplete" {
			found = true
		}
	}
	if !found {
		t.Fatal("conversation output schema does not require threadComplete")
	}
}

func TestSendQuestionToolDeclaration(t *testing.T) {
	svc := newService("")
	tool, ok := service.FindTool(svc.Tools(), "send_question")
	if !ok {
		t.Fatal("send_question tool is not registered")
	}
	if !tool.Write || len(tool.OutputSchema) == 0 || tool.Handler == nil {
		t.Fatal("send_question is not a write tool with an output schema and handler")
	}
	if !strings.Contains(tool.Description, "conversations") {
		t.Fatal("send_question description does not point at conversations after delivery_unknown")
	}
	var input map[string]any
	if err := json.Unmarshal(tool.InputSchema, &input); err != nil {
		t.Fatal("send_question input schema is not JSON")
	}
	if input["additionalProperties"] != false {
		t.Fatal("send_question input schema is not closed")
	}
	props, ok := input["properties"].(map[string]any)
	if !ok || len(props) != 4 {
		t.Fatal("send_question input schema does not name gp_id, register_id, subject and text only")
	}
	for _, name := range []string{"gp_id", "register_id", "subject", "text"} {
		prop, ok := props[name].(map[string]any)
		if !ok {
			t.Errorf("send_question input schema lacks %s", name)
			continue
		}
		if description, _ := prop["description"].(string); description == "" {
			t.Errorf("send_question input property %s has no description", name)
		}
	}
	required, ok := input["required"].([]any)
	if !ok || len(required) != 4 {
		t.Fatal("send_question input schema does not require all four fields")
	}
	seen := map[string]bool{}
	for _, value := range required {
		name, ok := value.(string)
		if !ok {
			t.Fatal("send_question required list has a non-string member")
		}
		seen[name] = true
	}
	for _, name := range []string{"gp_id", "register_id", "subject", "text"} {
		if !seen[name] {
			t.Errorf("send_question input schema does not require %s", name)
		}
	}
	var output map[string]any
	if err := json.Unmarshal(tool.OutputSchema, &output); err != nil {
		t.Fatal("send_question output schema is not JSON")
	}
	outProps, ok := output["properties"].(map[string]any)
	if !ok {
		t.Fatal("send_question output schema has no properties")
	}
	for _, name := range []string{"status", "message_id"} {
		if _, ok := outProps[name]; !ok {
			t.Errorf("send_question output schema lacks %s", name)
		}
	}
}
