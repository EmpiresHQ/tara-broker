package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/EmpiresHQ/tara-broker/store"
)

func TestTokenListAndGrantSectionsStartCollapsed(t *testing.T) {
	fx := newToolTokensFixture(t, healthProvider())
	tok, _ := seedToken(t, fx.store, "example",
		store.Grant{Service: "health", Selector: store.GrantSelf},
		store.Grant{Service: "health", Selector: store.GrantAllRepresented})
	page := fx.getTokens(t)
	row := tokenRow(t, page, "example")
	_, details, ok := strings.Cut(row, `<details class="token-access"><summary>1 service · 2 grants</summary>`)
	inside, actions, closed := strings.Cut(details, "</details>")
	if !ok || !closed || !strings.Contains(inside, "All represented people") || !strings.Contains(actions, "/edit") || !strings.Contains(actions, "/revoke") {
		t.Fatal("expected collapsed grants with separate actions")
	}
	for _, form := range []string{page, fx.editPage(t, tok.ID)} {
		for _, want := range []string{`<details class="grant-options">`, `id="grant-search"`, `class="grant-everyone"`, `data-selector="self"`, `data-selector="all_represented"`} {
			if !strings.Contains(form, want) {
				t.Errorf("grant form missing %s", want)
			}
		}
	}
}

// Compare the submitted controls in Chromium and exercise both POST handlers.
// Enable with TARA_TEST_BROWSER=1 and Playwright's Chromium installed for Node.
func TestGrantHeaderBrowser(t *testing.T) {
	if os.Getenv("TARA_TEST_BROWSER") != "1" {
		t.Skip("set TARA_TEST_BROWSER=1 for the Chromium check")
	}
	fx := newToolTokensFixture(t, healthProvider())
	tok, _ := seedToken(t, fx.store, "custom", store.Grant{Service: "health", Selector: store.GrantSelf, Tools: []store.ToolAccess{{Name: "pay", Write: true}}})
	handler := fx.d.Handler()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: adminCookieName, Value: fx.cookie})
		handler.ServeHTTP(w, r)
	}))
	fx.d.hosts = []string{server.Listener.Addr().String()}
	server.Start()
	defer server.Close()

	const script = `
		const {chromium}=require("playwright");
		const assert=require("node:assert/strict");
		(async()=>{
			const browser=await chromium.launch();
			try {
				const page=await browser.newPage();
				page.setDefaultTimeout(5000);
				const url=process.argv[1]+"/tokens";
				const header=page.locator(".grant-everyone input");
				const sections=page.locator(".grant-options[open]");
				const mixed=()=>header.evaluate(el=>el.indeterminate);
				const fields=()=>header.evaluate(el=>Array.from(new FormData(el.form))
						.filter(([name])=>["grant","alltools","write","tool","toolwrite"].includes(name)));
				await page.goto(url);
				assert.equal(await sections.count(),0);
				await header.click();
				assert.equal(await sections.count(),0);
				const shortcut=await fields();
				await page.fill("#grant-search","missing");
				assert.equal(await header.isVisible(),false);
				assert.deepEqual(await fields(),shortcut);
				await page.fill("#grant-search","HEALTH");
				await header.click();
				assert.deepEqual(await fields(),[]);
				await page.click(".grant-options > summary");
				await page.click('[data-selector="self"] [name=grant]');
				assert(await mixed());
				await page.click('[data-selector="all_represented"] [name=grant]');
				assert(await header.isChecked());
				assert(!await mixed());
				assert.deepEqual(await fields(),shortcut);
				await page.locator("[name=write]").first().click();
				assert(await mixed());
				await header.click();
				assert.deepEqual(await fields(),shortcut);
				await page.fill("#token-label","everyone");
				await page.click('.create-token button[type=submit]');
				await page.waitForSelector("#copy-token");

				const edit=url+"/"+process.argv[2]+"/edit";
				await page.goto(edit);
				assert(await mixed());
				await header.click();
				assert.equal(await sections.count(),0);
				assert.equal(await page.locator(".pick-tools summary").first().textContent(),"All tools");
				assert.deepEqual(await fields(),shortcut);
				await page.click('.edit-token button[type=submit]');
				await page.waitForURL(url);
				await page.goto(edit);
				assert(await header.isChecked());
				assert(!await mixed());
				await header.click();
				assert.deepEqual(await fields(),[]);
				await page.click('.edit-token button[type=submit]');
				await page.waitForURL(url);
			} finally {await browser.close();}
		})().catch(()=>{process.exitCode=1;});`
	// Discard all browser output, including any diagnostics about rendered fields.
	if err := exec.CommandContext(t.Context(), "node", "-e", script, server.URL, strconv.FormatInt(tok.ID, 10)).Run(); err != nil {
		t.Fatal("grant header browser check failed")
	}
	tokens, err := fx.store.ListTokens()
	if err != nil || len(tokens) != 2 {
		t.Fatal("expected a second token")
	}
	wantGrants(t, fx.store, tok.ID, nil)
	for _, token := range tokens {
		if token.Label == "everyone" {
			wantGrants(t, fx.store, token.ID, []store.Grant{{Service: "health", Selector: store.GrantAllRepresented}, {Service: "health", Selector: store.GrantSelf}})
		}
	}
}
