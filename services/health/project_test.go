package health

import (
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

// pickInput is the value TestPick narrows. It is written by the test: no
// portal answer is ever involved in this test.
const pickInput = `{
	"id": "internal-1",
	"meta": {"status": "SOLD", "internal": "x", "created": "2020-09-19"},
	"treatment": {
		"diagnosis": "R45.2",
		"ingredients": [
			{"code": "7297", "name": "one", "amount": {"value": 3.3, "unit": "MG"}},
			{"code": "22928", "name": "two", "amount": {"value": 5.5, "unit": "MG"}}
		]
	},
	"note": null,
	"nullParent": null,
	"nullList": null,
	"whole": {"kept": 1, "also": [1, 2], "deeper": {"x": 3}},
	"sparse": [{"name": "a"}, {"code": "x"}]
}`

func TestPick(t *testing.T) {
	value := taratest.DecodeJSON(t, pickInput)
	// The value before any pick, to check that pick leaves it alone.
	before := taratest.JSONText(t, value)

	cases := []struct {
		name  string
		paths []string
		want  string
	}{
		{
			name:  "a nested object",
			paths: []string{"meta.status"},
			want:  `{"meta":{"status":"SOLD"}}`,
		},
		{
			name:  "a field of every element of an array",
			paths: []string{"treatment.ingredients[].name"},
			want:  `{"treatment":{"ingredients":[{"name":"one"},{"name":"two"}]}}`,
		},
		{
			name:  "an object inside every element of an array",
			paths: []string{"treatment.ingredients[].amount"},
			want: `{"treatment":{"ingredients":[` +
				`{"amount":{"value":3.3,"unit":"MG"}},{"amount":{"value":5.5,"unit":"MG"}}]}}`,
		},
		{
			name:  "a missing key is skipped",
			paths: []string{"zzz", "meta.missing", "treatment.ingredients[].missing"},
			want:  `{"treatment":{"ingredients":[{},{}]}}`,
		},
		{
			name:  "a null value is kept",
			paths: []string{"note"},
			want:  `{"note":null}`,
		},
		{
			name:  "a null object parent is kept as it is",
			paths: []string{"nullParent.child"},
			want:  `{"nullParent":null}`,
		},
		{
			name:  "a null array parent is kept as it is",
			paths: []string{"nullList[].name"},
			want:  `{"nullList":null}`,
		},
		{
			name:  "a listed object is kept whole",
			paths: []string{"whole"},
			want:  `{"whole":{"kept":1,"also":[1,2],"deeper":{"x":3}}}`,
		},
		{
			name:  "several paths merge",
			paths: []string{"id", "meta.created", "whole.also"},
			want:  `{"id":"internal-1","meta":{"created":"2020-09-19"},"whole":{"also":[1,2]}}`,
		},
		{
			name:  "an element that holds none of the keys keeps its place",
			paths: []string{"sparse[].name"},
			want:  `{"sparse":[{"name":"a"},{}]}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			taratest.RequireJSON(t, "pick", pick(value, tc.paths...), tc.want)
		})
	}

	t.Run("paths apply to every element of a top-level array", func(t *testing.T) {
		list := taratest.DecodeJSON(t, `[{"a":1,"b":2},{"a":3,"c":4}]`)
		taratest.RequireJSON(t, "pick", pick(list, "a"), `[{"a":1},{"a":3}]`)
	})

	t.Run("no paths keeps nothing", func(t *testing.T) {
		taratest.RequireJSON(t, "pick", pick(value), `{}`)
	})

	t.Run("the input is not modified", func(t *testing.T) {
		if after := taratest.JSONText(t, value); after != before {
			t.Errorf("pick changed its input")
		}
	})

	t.Run("the result shares nothing with the input", func(t *testing.T) {
		input := taratest.DecodeJSON(t, pickInput)
		before := taratest.JSONText(t, input)

		// An object that a path keeps whole is copied, not shared.
		object, ok := pick(input, "whole").(map[string]any)
		if !ok {
			t.Fatalf("pick(input, \"whole\") did not return an object")
		}
		whole, ok := object["whole"].(map[string]any)
		if !ok {
			t.Fatalf("pick(input, \"whole\") returned no object under \"whole\"")
		}
		whole["kept"] = "changed"
		whole["also"].([]any)[0] = "changed"
		whole["deeper"].(map[string]any)["x"] = "changed"

		// An array that a path keeps whole is copied too, elements and all.
		array, ok := pick(input, "treatment.ingredients").(map[string]any)
		if !ok {
			t.Fatalf("pick(input, \"treatment.ingredients\") did not return an object")
		}
		ingredients, ok := array["treatment"].(map[string]any)["ingredients"].([]any)
		if !ok {
			t.Fatalf("pick(input, \"treatment.ingredients\") returned no array")
		}
		ingredients[0].(map[string]any)["name"] = "changed"
		ingredients[0].(map[string]any)["amount"].(map[string]any)["value"] = "changed"

		if after := taratest.JSONText(t, input); after != before {
			t.Errorf("the result of pick shares a map or a slice with its input")
		}
	})
}
