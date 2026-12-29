package maanteeamet

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
	"github.com/EmpiresHQ/tara-broker/tara/taratest"
)

const conformanceKitOtherSubject = "SUBJ-e5a20b17"

type conformanceCurrent struct {
	mu   sync.Mutex
	code string
}

func (c *conformanceCurrent) set(code string) {
	c.mu.Lock()
	c.code = code
	c.mu.Unlock()
}

func (c *conformanceCurrent) get() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.code
}

type conformanceProvider struct {
	*Service
	current *conformanceCurrent
}

func (p conformanceProvider) Tools() []service.Tool {
	tools := p.Service.Tools()
	out := make([]service.Tool, len(tools))
	for i, tool := range tools {
		orig := tool.Handler
		tool.Handler = func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error) {
			mapped := op
			if op != nil {
				copied := *op
				if copied.Subject.ID == conformanceKitOtherSubject {
					copied.Subject.ID = fakeOtherPersonID
				}
				if copied.Principal.ID == conformanceKitOtherSubject {
					copied.Principal.ID = fakeOtherPersonID
				}
				mapped = &copied
				p.current.set(copied.Subject.ID)
			} else {
				p.current.set("")
			}
			return orig(ctx, mapped, args)
		}
		out[i] = tool
	}
	return out
}

// TestConformance runs the suite every service plugin must pass.
func TestConformance(t *testing.T) {
	cur := &conformanceCurrent{}
	taratest.CheckProvider(t, conformanceProvider{Service: New(Options{}), current: cur},
		conformanceCases(t, cur), conformanceIdentity(t))
}

func conformanceCases(t *testing.T, cur *conformanceCurrent) []taratest.ToolCase {
	t.Helper()
	navTo := func(path string) string {
		return `<partial-response><redirect url="` + path + `"/></partial-response>`
	}
	subjectName := func(code string) string {
		if code == fakeOtherPersonID {
			return "Other Person"
		}
		return "Subject Person"
	}
	mainBody := func(code string) string {
		name := subjectName(code)
		return loggedInHTML(strings.ToUpper(name), name, code, pageOptions{}) + fakeMenusHTML("")
	}
	contentBody := func(kind, code string) string {
		name := subjectName(code)
		body := fakeContentHTML(kind, "")
		body = strings.ReplaceAll(body, testSubjectCode, code)
		body = strings.ReplaceAll(body, strings.ToUpper(testSubjectName), strings.ToUpper(name))
		return strings.ReplaceAll(body, testSubjectName, name)
	}
	script := func(kind string) func(*taratest.FakeClient) {
		return func(c *taratest.FakeClient) {
			c.OnFunc("main", func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: 200, Body: []byte(mainBody(cur.get()))}, nil
			}).OnFunc("navigate", func(tara.Request) (*tara.Response, error) {
				path := fakeMntDocumentsPath
				switch kind {
				case "vehicles":
					path = fakeMntVehiclesPath
				case "fees":
					path = fakeMntFeesPath
				}
				return &tara.Response{Status: 200, Body: []byte(navTo(path))}, nil
			}).OnFunc(kindEndpoint(kind), func(tara.Request) (*tara.Response, error) {
				return &tara.Response{Status: 200, Body: []byte(contentBody(kind, cur.get()))}, nil
			})
		}
	}
	return []taratest.ToolCase{
		{
			Name:      "whoami",
			Tool:      "whoami",
			Responses: map[string]string{"main": taratest.Testdata(t, "page.html")},
			SubjectID: testSubjectCode,
		},
		{
			Name:      "documents",
			Tool:      "documents",
			Script:    script("documents"),
			SubjectID: testSubjectCode,
		},
		{
			Name:      "vehicles",
			Tool:      "vehicles",
			Script:    script("vehicles"),
			SubjectID: testSubjectCode,
		},
		{
			Name:      "state_fees",
			Tool:      "state_fees",
			Script:    script("fees"),
			SubjectID: testSubjectCode,
		},
	}
}

func kindEndpoint(kind string) string {
	switch kind {
	case "documents":
		return "documents"
	case "vehicles":
		return "vehicles"
	default:
		return "state_fees"
	}
}

func conformanceIdentity(t *testing.T) taratest.IdentityCase {
	return taratest.IdentityCase{
		PrincipalID: testSubjectCode,
		Responses: map[string]string{
			"main": taratest.Testdata(t, "page.html"),
		},
	}
}
