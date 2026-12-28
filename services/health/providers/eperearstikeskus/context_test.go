package eperearstikeskus

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestContextDoctorProjection(t *testing.T) {
	sc, authenticated, err := parseContext(contextFixture(t, "self"))
	if err != nil || !authenticated {
		t.Fatalf("self context did not parse as authenticated: %v", err)
	}
	if sc.doctor == nil {
		t.Fatal("self context did not keep the doctor target")
	}
	want := doctorInfo{
		gpID:         600001,
		name:         "Test Doctor",
		profession:   "Test profession",
		speciality:   "Test speciality",
		registerID:   700001,
		registerCode: "TST001",
	}
	if *sc.doctor != want {
		t.Fatalf("doctor target = %+v, want %+v", *sc.doctor, want)
	}

	for _, tc := range []struct {
		name   string
		mutate func(map[string]json.RawMessage)
	}{
		{"null gp", func(top map[string]json.RawMessage) { top["gp"] = json.RawMessage("null") }},
		{"null register", func(top map[string]json.RawMessage) { top["register"] = json.RawMessage("null") }},
		{"missing gp key", func(top map[string]json.RawMessage) { delete(top, "gp") }},
		{"missing register key", func(top map[string]json.RawMessage) { delete(top, "register") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := contextFixtureTop(t, "self")
			tc.mutate(top)
			sc, authenticated, err := parseContext(marshalJSON(t, top))
			if err != nil || !authenticated {
				if tc.name == "missing gp key" || tc.name == "missing register key" {
					if !errors.Is(err, errUnreadableAnswer) {
						t.Fatalf("%s error = %v, want malformed", tc.name, err)
					}
					return
				}
				t.Fatalf("%s did not parse: %v", tc.name, err)
			}
			if sc.doctor != nil {
				t.Fatalf("%s kept a guessed doctor target", tc.name)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		mutate func(map[string]json.RawMessage)
	}{
		{"gp id string", func(top map[string]json.RawMessage) {
			var gp map[string]json.RawMessage
			_ = json.Unmarshal(top["gp"], &gp)
			gp["id"] = json.RawMessage(`"600001"`)
			top["gp"] = marshalJSON(t, gp)
		}},
		{"gp profession null", func(top map[string]json.RawMessage) {
			var gp map[string]json.RawMessage
			_ = json.Unmarshal(top["gp"], &gp)
			gp["profession"] = json.RawMessage("null")
			top["gp"] = marshalJSON(t, gp)
		}},
		{"gp person missing", func(top map[string]json.RawMessage) {
			var gp map[string]json.RawMessage
			_ = json.Unmarshal(top["gp"], &gp)
			delete(gp, "person")
			top["gp"] = marshalJSON(t, gp)
		}},
		{"register code missing", func(top map[string]json.RawMessage) {
			var reg map[string]json.RawMessage
			_ = json.Unmarshal(top["register"], &reg)
			delete(reg, "code")
			top["register"] = marshalJSON(t, reg)
		}},
		{"register id zero", func(top map[string]json.RawMessage) {
			var reg map[string]json.RawMessage
			_ = json.Unmarshal(top["register"], &reg)
			reg["id"] = json.RawMessage("0")
			top["register"] = marshalJSON(t, reg)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := contextFixtureTop(t, "self")
			tc.mutate(top)
			_, authenticated, err := parseContext(marshalJSON(t, top))
			if err == nil || !errors.Is(err, errUnreadableAnswer) {
				t.Fatalf("%s error = %v, want malformed (authenticated %v)", tc.name, err, authenticated)
			}
		})
	}
}
