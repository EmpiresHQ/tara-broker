package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/EmpiresHQ/tara-broker/mvp/internal/actors"
	"github.com/EmpiresHQ/tara-broker/mvp/internal/health"
	"github.com/EmpiresHQ/tara-broker/mvp/internal/tara"
)

// Request is one JSON-RPC call from the client.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is one JSON-RPC answer (or error) to the client.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is the JSON-RPC error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Serve runs the MCP server over stdio until stdin closes.
func Serve(ctx context.Context) error {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 1<<20), 1<<22)
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	enc := json.NewEncoder(out)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		if line == "" {
			continue
		}
		var req Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(Response{JSONRPC: "2.0", Error: &RPCError{Code: -32700, Message: "parse error"}})
			out.Flush()
			continue
		}
		if len(req.ID) == 0 { // notification
			continue
		}
		resp := handle(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
		out.Flush()
	}
	return in.Err()
}

func handle(ctx context.Context, req Request) Response {
	resp := Response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "tara-broker", "version": "0.1.0"},
			"instructions": "Holds TARA/Smart-ID portal sessions. login -> show the link+code to the " +
				"human, then login_wait to finish. Sessions are read-only: nothing here can move money. " +
				"Terviseportaal tokens die after ~15 min: call health_refresh before a batch of " +
				"health_* calls, and again between them if the batch is slow.",
		}
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		resp.Result = map[string]any{"tools": tools()}
	case "tools/call":
		var p callParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &RPCError{Code: -32602, Message: "invalid params"}
			return resp
		}
		text, err := dispatch(ctx, p.Name, p.Arguments)
		if err != nil {
			resp.Result = map[string]any{
				"content": []map[string]any{{"type": "text", "text": err.Error()}},
				"isError": true,
			}
			return resp
		}
		resp.Result = map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": false,
		}
	default:
		resp.Error = &RPCError{Code: -32601, Message: "method not found: " + req.Method}
	}
	return resp
}

func tools() []tool {
	list := []tool{
		{
			Name:        "services",
			Description: "List the portals this broker knows and their stored session state.",
			InputSchema: obj(nil),
		},
		{
			Name: "login",
			Description: "Start a Smart-ID login for a portal. Returns a device link and a short " +
				"verification code: show both to the human, they tap the link (phone) or scan it (QR) " +
				"and confirm with PIN1. Nothing is authenticated until login_wait finishes.",
			InputSchema: obj(map[string]any{
				"service": map[string]any{"type": "string", "description": "portal name, e.g. health or emta"},
				"mode":    map[string]any{"type": "string", "enum": []string{"link", "qr"}, "description": "link for phones (default), qr for a scannable code"},
			}, "service"),
		},
		{
			Name: "login_wait",
			Description: "Finish a started login: polls TARA until the human confirmed on the phone, " +
				"then stores the portal session.",
			InputSchema: obj(map[string]any{
				"service":         map[string]any{"type": "string"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "default 180"},
			}, "service"),
		},
		{
			Name:        "session_status",
			Description: "Ping the portal with the stored cookies and report whether the session is still alive.",
			InputSchema: obj(map[string]any{
				"service": map[string]any{"type": "string", "description": "omit to check every stored session"},
			}),
		},
		{
			Name: "http_get",
			Description: "Authenticated GET against a portal using the stored session. Read-only; " +
				"returns the response body (truncated) and the final URL.",
			InputSchema: obj(map[string]any{
				"service":   map[string]any{"type": "string"},
				"url":       map[string]any{"type": "string", "description": "absolute URL on that portal"},
				"max_chars": map[string]any{"type": "integer", "description": "default 20000"},
			}, "service", "url"),
		},
		{
			Name: "health_refresh",
			Description: "Slide the Terviseportaal session (GET /sso/refresh) and return the new expiry. " +
				"The token lives ~15 minutes and dies hard, so call this before the expiry — no phone needed.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_whoami",
			Description: "Terviseportaal /api/auth/current-user: name, isikukood, permissions, roles.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_appointments",
			Description: "Terviseportaal appointments (vastuvõtud) with time, place and practitioner.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_referrals",
			Description: "Terviseportaal referrals (saatekirjad) with issuer, target and validity.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_prescriptions",
			Description: "Prescriptions (retseptid) in a date range; defaults to the last 12 months.",
			InputSchema: obj(map[string]any{
				"from": map[string]any{"type": "string", "description": "YYYY-MM-DD, default 12 months ago"},
				"to":   map[string]any{"type": "string", "description": "YYYY-MM-DD, default today"},
			}),
		},
		{
			Name:        "health_history",
			Description: "Visits, analyses and procedures (health history) in a date range; defaults to 6 months.",
			InputSchema: obj(map[string]any{
				"from": map[string]any{"type": "string", "description": "YYYY-MM-DD, default 6 months ago"},
				"to":   map[string]any{"type": "string", "description": "YYYY-MM-DD, default today"},
			}),
		},
		{
			Name:        "health_benefits",
			Description: "Dental benefit, dental prosthesis benefit and blood type in one call.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_immunizations",
			Description: "Vaccinations actually given (/api/immunizations) plus what is recommended next.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_overview",
			Description: "One-shot dashboard: user, token expiry, family doctor, dental benefit, counts of appointments/referrals/prescriptions.",
			InputSchema: obj(nil),
		},
		{
			Name: "health_record",
			Description: "One health-history document in full (reception summary, imaging report, ambulance card). " +
				"id is the base64 document id from the /tervise-ajalugu URL (health_history returns it).",
			InputSchema: obj(map[string]any{
				"id":   map[string]any{"type": "string", "description": "base64 document id"},
				"kind": map[string]any{"type": "string", "enum": []string{"examination", "ambulance", "epicrisis"}, "description": "default examination"},
			}, "id"),
		},
		{
			Name:        "health_work",
			Description: "Work incapacity (sick-leave certificates) and work ability assessments.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_dental",
			Description: "Dental visits and the dental/prosthesis benefit balances.",
			InputSchema: obj(nil),
		},
		{
			Name: "health_certificates",
			Description: "Health certificates (driver's licence, etc.). Without id: the dashboard quicklinks; " +
				"with id: the full certificate document.",
			InputSchema: obj(map[string]any{
				"id": map[string]any{"type": "string", "description": "e.g. 1.3.6.1.4.1.28284.6.2.4.79_20210715194840430"},
			}),
		},
		{
			Name:        "health_profile",
			Description: "Profile settings: contact details, family doctor, insurance (EHIC, voluntary), bank account, representatives, consents.",
			InputSchema: obj(nil),
		},
		{
			Name:        "health_representatives",
			Description: "People the session may act for (children, guardianships) with their isikukood and relation type.",
			InputSchema: obj(nil),
		},
		{
			Name: "health_switch",
			Description: "Switch the active person of the session (self ↔ child). Affects every later health_* call and " +
				"persists until switched back — pass the authenticated person's own code to return to self.",
			InputSchema: obj(map[string]any{
				"id_code": map[string]any{"type": "string", "description": "isikukood of the person to act as"},
			}, "id_code"),
		},
		{
			Name: "actors",
			Description: "Identities the stored session may act for in a service — you (self), children, companies — " +
				"with the one currently active. Use service=health for Terviseportaal.",
			InputSchema: obj(map[string]any{
				"service": map[string]any{"type": "string", "description": "portal name, e.g. health"},
			}, "service"),
		},
		{
			Name: "act",
			Description: "Choose the actor (person or company) for a service. The choice is yours to keep: it is applied " +
				"to the session, remembered in the broker state and shown read-only on the dashboard. Reads without an " +
				"explicit `person` argument then see that actor.",
			InputSchema: obj(map[string]any{
				"service": map[string]any{"type": "string", "description": "portal name, e.g. health"},
				"actor":   map[string]any{"type": "string", "description": "isikukood / registry code from the actors tool"},
			}, "service", "actor"),
		},
	}
	return withPerson(list)
}

// withPerson advertises the optional "person" argument on every health tool
// that reads data, so an agent can act for a child without touching the
// session's default subject.
func withPerson(list []tool) []tool {
	for i := range list {
		n := list[i].Name
		if !strings.HasPrefix(n, "health_") || n == "health_switch" || n == "health_representatives" {
			continue
		}
		props, ok := list[i].InputSchema["properties"].(map[string]any)
		if !ok {
			props = map[string]any{}
			list[i].InputSchema["properties"] = props
		}
		props["person"] = map[string]any{
			"type":        "string",
			"description": "isikukood to act as (child); the session is switched for this call and restored afterwards",
		}
	}
	return list
}

func obj(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": map[string]any{}}
	if props != nil {
		schema["properties"] = props
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// pretty re-indents a JSON body for the tool output; invalid JSON is returned
// as-is (some endpoints answer an empty body, which is rendered as "null").
// Output is capped: a driver's-licence certificate is ~90 KB of JSON and would
// swamp an agent's context.
func pretty(raw json.RawMessage) string {
	var buf bytes.Buffer
	var text string
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		text = string(raw)
	} else {
		text = buf.String()
	}
	const limit = 20000
	if len(text) > limit {
		return text[:limit] + fmt.Sprintf("\n…(truncated, %d bytes total)", len(text))
	}
	return text
}

// countResult counts entries of a {"result":[…]} envelope.
func countResult(raw json.RawMessage) int {
	var wire struct {
		Result []json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return 0
	}
	return len(wire.Result)
}

// windowFromArgs reads optional from/to (YYYY-MM-DD) and falls back to the
// default rolling window.
func windowFromArgs(raw json.RawMessage, defMonths int) (time.Time, time.Time, error) {
	var args struct{ From, To string }
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid arguments: %w", err)
		}
	}
	from, to := health.Window(defMonths)
	if args.From != "" {
		t, err := time.Parse("2006-01-02", args.From)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("from: want YYYY-MM-DD: %w", err)
		}
		from = t
	}
	if args.To != "" {
		t, err := time.Parse("2006-01-02", args.To)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("to: want YYYY-MM-DD: %w", err)
		}
		to = t
	}
	return from, to, nil
}

func dispatch(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	// Explicit "act as": switch for the duration of one call, then restore.
	var scope struct {
		Person string `json:"person"`
	}
	_ = json.Unmarshal(raw, &scope)
	if scope.Person != "" && strings.HasPrefix(name, "health_") &&
		name != "health_switch" && name != "health_representatives" {
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		var out string
		err = c.As(ctx, scope.Person, func() error {
			var callErr error
			out, callErr = dispatchDirect(ctx, name, raw)
			return callErr
		})
		return out, err
	}
	return dispatchDirect(ctx, name, raw)
}

func dispatchDirect(ctx context.Context, name string, raw json.RawMessage) (string, error) {
	switch name {
	case "services":
		return listServices()
	case "login":
		var args struct{ Service, Mode, Phone, IDCode string }
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		_, p, err := tara.BeginWith(ctx, args.Service, tara.Options{
			Mode: tara.Mode(args.Mode), Phone: args.Phone, IDCode: args.IDCode,
		})
		if err != nil {
			return "", err
		}
		if err := tara.SavePending(p); err != nil {
			return "", err
		}
		if p.Mode == tara.ModeMID {
			return fmt.Sprintf("Mobile-ID: отправлен запрос на %s.\nКод контроля: %s (должен совпасть с тем, что на телефоне).\n"+
				"Подтверди PIN1 и вызови login_wait(service=%q).", p.Phone, p.ControlCode, p.Service), nil
		}
		code := p.AuthCode
		if code == "" {
			code = "(код в ссылке)"
		}
		return fmt.Sprintf("Открой ссылку и подтверди в Smart-ID.\n\n%s\n\nКод проверки: %s\n\n"+
			"Потом вызови login_wait(service=%q).", p.DeviceLink, code, p.Service), nil
	case "login_wait":
		var args struct {
			Service        string
			TimeoutSeconds int `json:"timeout_seconds"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		p, err := tara.LoadPending(args.Service)
		if err != nil {
			return "", fmt.Errorf("no pending login for %q (call login first): %w", args.Service, err)
		}
		jar := tara.NewJar()
		jar.Load(p.Cookies)
		f, err := tara.Resume(ctx, p, jar)
		if err != nil {
			return "", err
		}
		timeout := time.Duration(args.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = 180 * time.Second
		}
		if err := f.Wait(ctx, timeout); err != nil {
			return "", err
		}
		sess, err := f.Accept(ctx)
		if err != nil {
			return "", err
		}
		if err := tara.SaveSession(sess); err != nil {
			return "", err
		}
		_ = tara.ClearPending(p.Service)
		return fmt.Sprintf("OK: сессия %s сохранена (cookies=%d, final=%s).",
			sess.Service, len(sess.Cookies), sess.FinalURL), nil
	case "session_status":
		var args struct{ Service string }
		_ = json.Unmarshal(raw, &args)
		return statusText(ctx, args.Service)
	case "http_get":
		var args struct {
			Service  string
			URL      string `json:"url"`
			MaxChars int    `json:"max_chars"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		sess, err := tara.LoadSession(args.Service)
		if err != nil {
			return "", fmt.Errorf("no stored session for %q: %w", args.Service, err)
		}
		body, finalURL, err := sess.Get(ctx, args.URL)
		if err != nil {
			return "", err
		}
		limit := args.MaxChars
		if limit <= 0 {
			limit = 20000
		}
		text := string(body)
		if len(text) > limit {
			text = text[:limit] + "\n…(truncated)"
		}
		return fmt.Sprintf("URL: %s\n\n%s", finalURL, text), nil
	case "health_refresh":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		ti, err := c.Refresh(ctx)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("refreshed: expires %s (%s left, amr=%s)",
			ti.ExpiresAt.Local().Format("15:04:05"),
			time.Until(ti.ExpiresAt).Round(time.Minute), ti.AMR), nil
	case "health_whoami":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		raw, err := c.CurrentUser(ctx)
		if err != nil {
			return "", err
		}
		return pretty(raw), nil
	case "health_appointments":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		raw, err := c.Appointments(ctx)
		if err != nil {
			return "", err
		}
		return pretty(raw), nil
	case "health_referrals":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		raw, err := c.Referrals(ctx)
		if err != nil {
			return "", err
		}
		return pretty(raw), nil
	case "health_prescriptions":
		from, to, err := windowFromArgs(raw, 12)
		if err != nil {
			return "", err
		}
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		body, err := c.Prescriptions(ctx, from, to)
		if err != nil {
			return "", err
		}
		return pretty(body), nil
	case "health_history":
		from, to, err := windowFromArgs(raw, 6)
		if err != nil {
			return "", err
		}
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		body, err := c.HealthHistory(ctx, from, to)
		if err != nil {
			return "", err
		}
		return pretty(body), nil
	case "health_benefits":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		dental, err := c.DentalBenefit(ctx)
		if err != nil {
			return "", err
		}
		prosthesis, err := c.DentalProsthesisBenefit(ctx)
		if err != nil {
			return "", err
		}
		blood, err := c.BloodType(ctx)
		if err != nil {
			return "", err
		}
		combined, _ := json.MarshalIndent(map[string]json.RawMessage{
			"dental": dental, "dentalProsthesis": prosthesis, "bloodType": blood,
		}, "", "  ")
		return string(combined), nil
	case "health_immunizations":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		history, err := c.ImmunizationHistory(ctx)
		if err != nil {
			return "", err
		}
		recs, err := c.Immunizations(ctx)
		if err != nil {
			return "", err
		}
		combined, _ := json.MarshalIndent(map[string]json.RawMessage{
			"given": history, "recommendations": recs,
		}, "", "  ")
		return string(combined), nil
	case "health_overview":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		user, err := c.CurrentUser(ctx)
		if err != nil {
			return "", err
		}
		ti, err := c.TokenInfo(ctx)
		if err != nil {
			return "", err
		}
		doc, err := c.PractitionerDetails(ctx)
		if err != nil {
			return "", err
		}
		dental, err := c.DentalBenefit(ctx)
		if err != nil {
			return "", err
		}
		appts, err := c.Appointments(ctx)
		if err != nil {
			return "", err
		}
		refs, err := c.Referrals(ctx)
		if err != nil {
			return "", err
		}
		from, to := health.Window(12)
		rx, err := c.Prescriptions(ctx, from, to)
		if err != nil {
			return "", err
		}
		combined, _ := json.MarshalIndent(map[string]any{
			"user":   json.RawMessage(user),
			"token":  map[string]any{"expiresAt": ti.ExpiresAt.Local().Format(time.RFC3339), "amr": ti.AMR, "minutesLeft": int(time.Until(ti.ExpiresAt).Minutes())},
			"doctor": json.RawMessage(doc),
			"dental": json.RawMessage(dental),
			"counts": map[string]int{"appointments": countResult(appts), "referrals": countResult(refs), "prescriptions": countResult(rx)},
		}, "", "  ")
		return string(combined), nil
	case "health_record":
		var args struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if args.ID == "" {
			return "", fmt.Errorf("id is required (the base64 document id from /tervise-ajalugu)")
		}
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		rec, err := c.Record(ctx, args.ID, health.RecordKind(args.Kind))
		if err != nil {
			return "", err
		}
		return pretty(rec), nil
	case "health_work":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		incap, err := c.WorkIncapacity(ctx)
		if err != nil {
			return "", err
		}
		ability, err := c.WorkAbility(ctx, time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local))
		if err != nil {
			return "", err
		}
		combined, _ := json.MarshalIndent(map[string]json.RawMessage{
			"incapacity": incap, "ability": ability,
		}, "", "  ")
		return string(combined), nil
	case "health_dental":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		visits, err := c.Dental(ctx)
		if err != nil {
			return "", err
		}
		detail, err := c.DentalVisits(ctx)
		if err != nil {
			return "", err
		}
		dental, err := c.DentalBenefit(ctx)
		if err != nil {
			return "", err
		}
		prosthesis, err := c.DentalProsthesisBenefit(ctx)
		if err != nil {
			return "", err
		}
		combined, _ := json.MarshalIndent(map[string]json.RawMessage{
			"visits": visits, "visitDetails": detail,
			"benefit": dental, "prosthesisBenefit": prosthesis,
		}, "", "  ")
		return string(combined), nil
	case "health_certificates":
		var args struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &args)
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		if args.ID == "" {
			links, err := c.QuickLinks(ctx)
			if err != nil {
				return "", err
			}
			return pretty(links), nil
		}
		cert, err := c.Certificate(ctx, args.ID)
		if err != nil {
			return "", err
		}
		return pretty(cert), nil
	case "health_profile":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		parts := map[string]func(context.Context) (json.RawMessage, error){
			"contact":         c.ContactDetails,
			"doctor":          c.PractitionerDetails,
			"ehic":            c.EuropeanHealthInsuranceCard,
			"voluntary":       c.VoluntaryInsurance,
			"bankAccount":     c.BankAccounts,
			"representatives": c.Representatives,
			"consents":        c.Consents,
			"relatedPersons":  c.RelatedPersons,
		}
		out := map[string]json.RawMessage{}
		for name, fn := range parts {
			v, err := fn(ctx)
			if err != nil {
				return "", fmt.Errorf("%s: %w", name, err)
			}
			out[name] = v
		}
		combined, _ := json.MarshalIndent(out, "", "  ")
		return string(combined), nil
	case "health_representatives":
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		reps, err := c.Representatives(ctx)
		if err != nil {
			return "", err
		}
		return pretty(reps), nil
	case "health_switch":
		var args struct {
			IDCode string `json:"id_code"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if args.IDCode == "" {
			return "", fmt.Errorf("id_code is required")
		}
		c, err := health.Open("health")
		if err != nil {
			return "", err
		}
		if err := c.Switch(ctx, args.IDCode); err != nil {
			return "", err
		}
		user, err := c.CurrentUser(ctx)
		if err != nil {
			return "", err
		}
		var who struct {
			Name                string   `json:"name"`
			IDCode              string   `json:"idCode"`
			RepresentationTypes []string `json:"representationTypes"`
		}
		_ = json.Unmarshal(user, &who)
		return fmt.Sprintf("active person: %s (%s), representation=%v\n%s",
			who.Name, who.IDCode, who.RepresentationTypes, pretty(user)), nil
	case "actors":
		var args struct{ Service string }
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if args.Service == "" {
			args.Service = "health"
		}
		src, err := actors.Open(args.Service)
		if err != nil {
			return "", err
		}
		list, err := src.Actors(ctx)
		if err != nil {
			return "", err
		}
		lines := make([]string, 0, len(list)+1)
		for _, a := range list {
			mark := " "
			if a.Active {
				mark = "*"
			}
			rel := a.Relation
			if rel == "" {
				rel = a.Kind
			}
			note := ""
			if !a.Switchable {
				note = "  (relation only — the portal refuses a switch)"
			}
			lines = append(lines, fmt.Sprintf("%s %s  %-22s %-8s [%s]%s", mark, a.ID, a.Name, a.Kind, rel, note))
		}
		if chosen, ok := actors.Remembered(args.Service); ok {
			lines = append(lines, fmt.Sprintf("remembered: %s (%s) at %s", chosen.ID, chosen.Name, chosen.At.Format(time.RFC3339)))
		}
		if len(lines) == 0 {
			return "no actors", nil
		}
		return strings.Join(lines, "\n"), nil
	case "act":
		var args struct{ Service, Actor string }
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
		if args.Service == "" {
			args.Service = "health"
		}
		if args.Actor == "" {
			return "", fmt.Errorf("actor is required (list them with the actors tool)")
		}
		src, err := actors.Open(args.Service)
		if err != nil {
			return "", err
		}
		if err := src.Activate(ctx, args.Actor); err != nil {
			return "", err
		}
		active, err := src.Active(ctx)
		if err != nil {
			return "", err
		}
		if err := actors.Remember(actors.Choice{Service: args.Service, ID: active.ID, Name: active.Name}); err != nil {
			return "", fmt.Errorf("activated %s but could not remember the choice: %w", active.Name, err)
		}
		return fmt.Sprintf("acting as %s (%s, %s) on %s — remembered for later calls",
			active.Name, active.ID, active.Relation, args.Service), nil
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

func listServices() (string, error) {
	sessions, _ := tara.ListSessions()
	byName := map[string]*tara.Session{}
	for _, s := range sessions {
		byName[s.Service] = s
	}
	var b strings.Builder
	b.WriteString("Порталы:\n")
	for _, name := range tara.Names() {
		svc, _ := tara.Lookup(name)
		fmt.Fprintf(&b, "- %s (%s)", name, svc.Title)
		if s, ok := byName[name]; ok {
			fmt.Fprintf(&b, " — сессия: alive=%t, saved %s", s.Alive, s.SavedAt.Format("2006-01-02 15:04"))
		} else {
			b.WriteString(" — сессии нет")
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

func statusText(ctx context.Context, service string) (string, error) {
	if service == "" {
		sessions, err := tara.ListSessions()
		if err != nil {
			return "", err
		}
		if len(sessions) == 0 {
			return "Сохранённых сессий нет.", nil
		}
		var b strings.Builder
		for _, s := range sessions {
			alive, finalURL, err := s.Check(ctx)
			fmt.Fprintf(&b, "%s (final=%s, err=%v)\n", s.Describe(), finalURL, err)
			_ = alive
		}
		return b.String(), nil
	}
	s, err := tara.LoadSession(service)
	if err != nil {
		return "", fmt.Errorf("no stored session for %q: %w", service, err)
	}
	alive, finalURL, err := s.Check(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("alive=%t final=%s checked=%s ctxLen=%d", alive, finalURL,
		time.Now().Format("15:04:05"), len(s.Cookies)), nil
}
