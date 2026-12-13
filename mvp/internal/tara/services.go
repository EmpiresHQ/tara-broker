package tara

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Service describes one portal that logs in through TARA.
type Service struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	// Start is the URL whose redirect chain is supposed to end at TARA.
	Start string `json:"start"`
	// Ping is a cheap authenticated URL used by keepalive.
	Ping string `json:"ping"`
	// ReachTARA runs an optional intermediate step (EMTA needs one POST).
	ReachTARA func(ctx context.Context, c *Client, body []byte, finalURL string) ([]byte, string, error)
	// AfterAccept pulls whatever token the portal keeps besides cookies.
	AfterAccept func(ctx context.Context, c *Client) (map[string]string, error)
}

var (
	authstRe = regexp.MustCompile(`action="provider=tara\.smartid"[^>]*>[\s\S]*?name="authst"\s+value="([^"]+)"`)
)

// Services is the registry the broker knows about.
var Services = map[string]Service{
	"health": {
		Name:  "health",
		Title: "Terviseportaal (health records)",
		Start: "https://minu.terviseportaal.ee/sso/login?redirect_uri=" +
			"https%3A%2F%2Fminu.terviseportaal.ee%2Ftoolaud%2Fet%2F&ui_locales=et",
		Ping: "https://minu.terviseportaal.ee/api/auth/current-user",
	},
	"emta": {
		Name:  "emta",
		Title: "EMTA / e-MTA (tax board)",
		Start: "https://maasikas.emta.ee/customer-portal/client/taxes",
		Ping:  "https://maasikas.emta.ee/customer-portal/client/taxes",
		ReachTARA: func(ctx context.Context, c *Client, body []byte, finalURL string) ([]byte, string, error) {
			if !strings.Contains(finalURL, "/v1/login") {
				return body, finalURL, nil
			}
			m := authstRe.FindSubmatch(body)
			if m == nil {
				// EMTA replaced its login page with a JS single-page app: the
				// authst token is no longer rendered into the HTML and the TARA
				// handoff happens over an XHR we have not reverse-engineered.
				return nil, "", fmt.Errorf("emta: login page is a JS single-page app (no authst in HTML) — " +
					"the TARA handoff needs the page's XHR call, see README → Status (WIP)")
			}
			return c.PostForm(ctx, "https://maasikas.emta.ee/v1/provider=tara.smartid",
				url.Values{"authst": {string(m[1])}}, finalURL)
		},
		AfterAccept: func(ctx context.Context, c *Client) (map[string]string, error) {
			body, _, err := c.Get(ctx, "https://maasikas.emta.ee/customer-portal/client/access-token?returnUrl="+
				url.QueryEscape("https://maasikas.emta.ee/customer-portal/client/taxes"))
			if err != nil {
				return nil, err
			}
			var out struct {
				AccessToken   string `json:"accessToken"`
				SessionID     string `json:"sessionId"`
				ApplicationID string `json:"applicationId"`
				Role          string `json:"role"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				return nil, fmt.Errorf("EMTA access-token: %w", err)
			}
			extra := map[string]string{}
			if out.AccessToken != "" {
				extra["access_token"] = out.AccessToken
			}
			if out.SessionID != "" {
				extra["session_id"] = out.SessionID
			}
			if out.Role != "" {
				extra["role"] = out.Role
			}
			return extra, nil
		},
	},
}

// Lookup resolves a service by name.
func Lookup(name string) (Service, error) {
	s, ok := Services[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return Service{}, fmt.Errorf("unknown service %q (known: %s)", name, strings.Join(Names(), ", "))
	}
	return s, nil
}

// Names lists registered services.
func Names() []string {
	out := make([]string, 0, len(Services))
	for k := range Services {
		out = append(out, k)
	}
	return out
}
