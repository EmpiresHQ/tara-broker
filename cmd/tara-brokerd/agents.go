package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/EmpiresHQ/tara-broker/agents"
	"github.com/EmpiresHQ/tara-broker/daemon"
	"github.com/EmpiresHQ/tara-broker/tara"
)

// The installer talks to the running daemon over the dashboard's HTTP port,
// with the admin password: the daemon holds the database exclusively. The
// token it creates appears in the output only for codex, which reads it from
// an environment variable; everywhere else it goes straight into the agent's
// own configuration. No error message of this file carries a token, the
// password, a cookie or the CSRF value.

const (
	defaultDashboardAddr = "http://127.0.0.1:8788"

	agentsPrompt = "Agents to connect (numbers, or all): "

	terminalPasswordAttempts = 3
	pipedPasswordAttempts    = 1

	dashboardRequestTimeout = 30 * time.Second
	dashboardAnswerLimit    = 1 << 20

	restartSentence = "Agents that were already running must be restarted to see the new server."
)

// errWrongPassword is the dashboard's refusal of a wrong password (HTTP 401).
// It is a sentinel so that a terminal gets another attempt, while any other
// login failure ends the command at once.
var errWrongPassword = errors.New("wrong password")

// runAgents dispatches "tara-brokerd agents ...".
func runAgents(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "install" {
		usage(stderr)
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fail(stderr, fmt.Errorf("cannot find the home directory: %w", err))
	}
	env := agents.Env{
		Home:     home,
		LookPath: exec.LookPath,
		Run:      runAgentCommand,
	}
	return agentsInstall(args[1:], stdin, stdout, stderr, env, readAdminPassword)
}

// readAdminPassword asks for the dashboard's admin password. On a terminal it
// reads once without echo; from a pipe it reads the first line through the
// same buffered reader the questions use, so selections that arrived in the
// same pipe are not lost.
func readAdminPassword(stdin io.Reader, br *bufio.Reader, stderr io.Writer) (string, bool, error) {
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		password, err := readPasswordOnce(stderr, int(f.Fd()), "Admin password: ")
		return password, true, err
	}
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, fmt.Errorf("cannot read the password: %w", err)
	}
	return strings.TrimRight(line, "\r\n"), false, nil
}

// runAgentCommand runs one agent program. The token reaches the program only
// on standard input, never in its arguments, and the program's own output is
// discarded so that nothing it prints (possibly including the token) reaches
// the operator's terminal.
func runAgentCommand(ctx context.Context, stdin, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	return cmd.Run()
}

// grantService and grantActor are the services and identities of GET
// /api/grants.
type grantService struct {
	Name      string       `json:"name"`
	Title     string       `json:"title"`
	Connected bool         `json:"connected"`
	Actors    []grantActor `json:"actors"`
}

type grantActor struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Relation string `json:"relation"`
}

type grantsAnswer struct {
	MCPURL   string         `json:"mcp_url"`
	Services []grantService `json:"services"`
}

// grantRequest is one grant of POST /api/tokens.
type grantRequest struct {
	Service string `json:"service"`
	Actor   string `json:"actor"`
}

// dashboardClient is the installer's connection to the running daemon's
// dashboard. It keeps the session cookie and CSRF value from the login answer.
type dashboardClient struct {
	base       string
	origin     string
	cookie     string
	csrf       string
	httpClient *http.Client
}

// newDashboardClient validates the dashboard address and builds a client for
// it.
func newDashboardClient(addr string) (*dashboardClient, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil, errors.New("empty dashboard address")
	}
	if strings.ContainsAny(addr, "\r\n") {
		return nil, errors.New("the dashboard address contains a line break")
	}
	u, err := url.Parse(addr)
	if err != nil {
		return nil, errors.New("the dashboard address is not a valid URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the dashboard address must start with http:// or https://")
	}
	if u.Host == "" {
		return nil, errors.New("the dashboard address needs a host")
	}
	if u.User != nil {
		return nil, errors.New("the dashboard address must not contain a user name")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the dashboard address must not contain a query or fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, errors.New("the dashboard address must not contain a path")
	}
	base := u.Scheme + "://" + u.Host
	return &dashboardClient{
		base:   base,
		origin: base,
		httpClient: &http.Client{
			Timeout: dashboardRequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// send performs one request and returns the response and its body. A network
// failure is reported with the one sentence the owner can act on, naming the
// address tried. The response body is never part of an error.
func (dc *dashboardClient) send(method, path string, body []byte, contentType string, headers map[string]string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dashboardRequestTimeout)
	defer cancel()

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, dc.base+path, reader)
	if err != nil {
		return nil, nil, errors.New("cannot build the request to the dashboard")
	}
	if body != nil && contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", dc.origin)
	}
	if dc.cookie != "" {
		req.Header.Set("Cookie", dc.cookie)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}

	resp, err := dc.httpClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot reach the dashboard at %s: the daemon must be running", dc.base)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, dashboardAnswerLimit))
	if err != nil {
		return nil, nil, errors.New("cannot read the dashboard's answer")
	}
	return resp, data, nil
}

// login exchanges the admin password for a session cookie and the session's
// CSRF value.
func (dc *dashboardClient) login(password string) error {
	body, err := json.Marshal(map[string]string{"password": password})
	if err != nil {
		return errors.New("cannot build the login request")
	}
	resp, data, err := dc.send(http.MethodPost, "/api/login", body, "application/json", nil)
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var answer struct {
			CSRF string `json:"csrf"`
		}
		if err := json.Unmarshal(data, &answer); err != nil || answer.CSRF == "" {
			return errors.New("the dashboard sent an invalid login answer")
		}
		var cookies []string
		for _, c := range resp.Cookies() {
			cookies = append(cookies, c.Name+"="+c.Value)
		}
		if len(cookies) == 0 {
			return errors.New("the dashboard did not return a session cookie")
		}
		dc.csrf = answer.CSRF
		dc.cookie = strings.Join(cookies, "; ")
		return nil
	case http.StatusUnauthorized:
		return errWrongPassword
	case http.StatusTooManyRequests:
		var answer struct {
			RetryAfterSeconds int `json:"retry_after_seconds"`
		}
		_ = json.Unmarshal(data, &answer)
		if answer.RetryAfterSeconds > 0 {
			return fmt.Errorf("too many attempts; try again in %d seconds", answer.RetryAfterSeconds)
		}
		return errors.New("too many attempts")
	case http.StatusServiceUnavailable:
		return errors.New("the dashboard is not ready")
	default:
		return fmt.Errorf("the dashboard refused the login (HTTP %d)", resp.StatusCode)
	}
}

// grants reads the services, identities and MCP address the dashboard offers.
func (dc *dashboardClient) grants() (grantsAnswer, error) {
	resp, data, err := dc.send(http.MethodGet, "/api/grants", nil, "", nil)
	if err != nil {
		return grantsAnswer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return grantsAnswer{}, fmt.Errorf("the dashboard refused to list the grants (HTTP %d)", resp.StatusCode)
	}
	var answer grantsAnswer
	if err := json.Unmarshal(data, &answer); err != nil {
		return grantsAnswer{}, errors.New("the dashboard sent an invalid grants answer")
	}
	return answer, nil
}

// createToken creates one agent token with exactly these grants.
func (dc *dashboardClient) createToken(label string, grants []grantRequest) (id, token string, err error) {
	body, err := json.Marshal(struct {
		Label  string         `json:"label"`
		Grants []grantRequest `json:"grants"`
	}{Label: label, Grants: grants})
	if err != nil {
		return "", "", errors.New("cannot build the token request")
	}
	resp, data, err := dc.send(http.MethodPost, "/api/tokens", body, "application/json", map[string]string{
		"X-CSRF-Token": dc.csrf,
	})
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", dashboardError(data, resp.StatusCode)
	}
	var answer struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &answer); err != nil || answer.ID == "" || answer.Token == "" {
		return "", "", errors.New("the dashboard sent an invalid token answer")
	}
	return answer.ID, answer.Token, nil
}

// revokeToken revokes one token through the dashboard's existing revoke form
// route.
func (dc *dashboardClient) revokeToken(id string) error {
	if id == "" {
		return errors.New("empty token id")
	}
	form := url.Values{"csrf": {dc.csrf}}.Encode()
	resp, _, err := dc.send(http.MethodPost, "/tokens/"+url.PathEscape(id)+"/revoke",
		[]byte(form), "application/x-www-form-urlencoded", nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tokens" {
		return fmt.Errorf("the dashboard did not confirm the token revocation (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// dashboardError returns the error text of a JSON refusal, or a plain sentence
// when the answer carried none.
func dashboardError(data []byte, status int) error {
	var answer struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err == nil {
		if msg := strings.TrimSpace(answer.Error); msg != "" {
			return errors.New(msg)
		}
	}
	return fmt.Errorf("the dashboard refused the request (HTTP %d)", status)
}

// actorChoice is one identity an agent may be granted, with the line shown to
// the owner.
type actorChoice struct {
	service string
	actor   string
	label   string
}

// personChoice is one person found in the connected services. The same id is
// the same person in every service; the name and relation come from the first
// service the person appears in.
type personChoice struct {
	name     string
	relation string
	services []string
	pairs    []actorChoice
}

// line is the question's subject: "Mari Maasikas (SELF) — health, fines".
func (p personChoice) line() string {
	return fmt.Sprintf("%s (%s) — %s", p.name, p.relation, strings.Join(p.services, ", "))
}

// groupPeople groups the identities of the connected services by actor id,
// keeping the order of first appearance.
func groupPeople(connected []grantService) []personChoice {
	byID := make(map[string]int)
	var people []personChoice
	for _, svc := range connected {
		for _, actor := range svc.Actors {
			idx, ok := byID[actor.ID]
			if !ok {
				idx = len(people)
				byID[actor.ID] = idx
				people = append(people, personChoice{
					name:     actor.Name,
					relation: actor.Relation,
				})
			}
			p := &people[idx]
			haveService := false
			for _, name := range p.services {
				if name == svc.Name {
					haveService = true
					break
				}
			}
			if !haveService {
				p.services = append(p.services, svc.Name)
			}
			p.pairs = append(p.pairs, actorChoice{
				service: svc.Name,
				actor:   actor.ID,
				label:   fmt.Sprintf("%s: %s (%s)", svc.Name, actor.Name, actor.Relation),
			})
		}
	}
	return people
}

// agentsUpdateSkills rewrites the tara-broker skill of the detected agents
// (or only the named ones) and touches nothing else: after a release the
// skill changes, while each agent keeps its token and its grants. Every name
// is checked before anything is written.
func agentsUpdateSkills(names []string, dryRun bool, stdout, stderr io.Writer, env agents.Env) int {
	known := make(map[string]bool)
	for _, a := range agents.All() {
		known[a.Name] = true
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		if !known[n] {
			return fail(stderr, fmt.Errorf("unknown agent %q", n))
		}
		want[n] = true
	}
	var targets []agents.Agent
	for _, a := range agents.All() {
		if len(want) > 0 && !want[a.Name] {
			continue
		}
		if !a.Detected(env) {
			if want[a.Name] {
				return fail(stderr, fmt.Errorf("agent %q is not installed", a.Name))
			}
			continue
		}
		targets = append(targets, a)
	}
	if len(targets) == 0 {
		return fail(stderr, errors.New("no supported agents found on this machine"))
	}
	failed := false
	for _, a := range targets {
		if dryRun {
			fmt.Fprintf(stdout, "would update the %s skill\n", a.Name)
			continue
		}
		if err := a.InstallSkill(env); err != nil {
			fmt.Fprintf(stdout, "%s: failed: %s\n", a.Name, oneLine(err.Error()))
			failed = true
			continue
		}
		fmt.Fprintf(stdout, "%s: skill updated\n", a.Name)
	}
	if failed {
		return 1
	}
	return 0
}

// agentsInstall implements "tara-brokerd agents install". Questions and
// prompts go to stderr, results to stdout; stdin and the password reader are
// injected so tests need no terminal.
func agentsInstall(args []string, stdin io.Reader, stdout, stderr io.Writer, env agents.Env, readPassword func(io.Reader, *bufio.Reader, io.Writer) (string, bool, error)) int {
	fs := flag.NewFlagSet("tara-brokerd agents install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dashboardFlag := fs.String("dashboard", "", "address of the running daemon's dashboard (default: the saved address, else http://127.0.0.1:8788)")
	stateDir := fs.String("state-dir", "", "state directory of the daemon (default: the user's state directory)")
	dryRun := fs.Bool("dry-run", false, "show what would be done without creating tokens or changing files")
	everyone := fs.Bool("everyone", false, "grant every person without asking")
	skillsOnly := fs.Bool("skills-only", false, "only update the tara-broker skill of the installed agents; no password, no new tokens")
	var agentFlags stringList
	fs.Var(&agentFlags, "agent", "connect only this agent; repeatable")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		usage(stderr)
		return 2
	}

	if *skillsOnly {
		return agentsUpdateSkills(agentFlags, *dryRun, stdout, stderr, env)
	}

	addr := strings.TrimSpace(*dashboardFlag)
	if addr == "" {
		if v := strings.TrimSpace(os.Getenv("TARA_BROKERD_DASHBOARD_ADDR")); v != "" {
			addr = "http://" + v
		} else {
			dir := flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")
			if dir == "" {
				defaultDir, err := daemon.DefaultStateDir()
				if err != nil {
					return fail(stderr, err)
				}
				dir = defaultDir
			}
			saved, err := daemon.ReadAddresses(dir)
			if err != nil {
				return fail(stderr, err)
			}
			if saved.DashboardAddr != "" {
				addr = "http://" + saved.DashboardAddr
			} else {
				addr = defaultDashboardAddr
			}
		}
	}
	client, err := newDashboardClient(addr)
	if err != nil {
		return fail(stderr, err)
	}

	allAgents := agents.All()
	requested := make(map[string]bool, len(agentFlags))
	for _, name := range agentFlags {
		found := false
		for _, a := range allAgents {
			if a.Name == name {
				found = true
				break
			}
		}
		if !found {
			names := make([]string, 0, len(allAgents))
			for _, a := range allAgents {
				names = append(names, a.Name)
			}
			return fail(stderr, fmt.Errorf("unknown agent %q (supported: %s)", name, strings.Join(names, ", ")))
		}
		requested[name] = true
	}

	var detected []agents.Agent
	detectedSet := make(map[string]bool, len(allAgents))
	for _, a := range allAgents {
		if a.Detected(env) {
			detected = append(detected, a)
			detectedSet[a.Name] = true
			fmt.Fprintf(stdout, "%s (%s): found\n", a.Name, a.Title)
		} else {
			fmt.Fprintf(stdout, "%s (%s): not found\n", a.Name, a.Title)
		}
	}
	if len(detected) == 0 {
		return fail(stderr, errors.New("no supported agents found on this machine"))
	}

	var chosen []agents.Agent
	if len(agentFlags) > 0 {
		for _, a := range allAgents {
			if !requested[a.Name] {
				continue
			}
			if !detectedSet[a.Name] {
				return fail(stderr, fmt.Errorf("agent %q is not installed", a.Name))
			}
			chosen = append(chosen, a)
		}
	}

	br := bufio.NewReader(stdin)
	var password string
	attempts := pipedPasswordAttempts
	for attempt := 1; ; attempt++ {
		var interactive bool
		var err error
		password, interactive, err = readPassword(stdin, br, stderr)
		if err != nil {
			return fail(stderr, err)
		}
		if attempt == 1 && interactive {
			attempts = terminalPasswordAttempts
		}
		if password == "" {
			return fail(stderr, errors.New("the password is empty"))
		}
		err = client.login(password)
		if err == nil {
			break
		}
		if !errors.Is(err, errWrongPassword) || attempt >= attempts {
			return fail(stderr, err)
		}
		fmt.Fprintln(stderr, err)
	}

	grants, err := client.grants()
	if err != nil {
		return fail(stderr, err)
	}

	var connected []grantService
	for _, svc := range grants.Services {
		if !svc.Connected {
			continue
		}
		connected = append(connected, svc)
	}
	if len(connected) == 0 {
		return fail(stderr, errors.New("no service is connected; log in on the dashboard first"))
	}
	people := groupPeople(connected)
	if len(people) == 0 {
		return fail(stderr, errors.New("no identities are available to grant"))
	}
	if grants.MCPURL == "" {
		return fail(stderr, errors.New("the dashboard did not report an MCP address"))
	}

	if len(chosen) == 0 {
		fmt.Fprintln(stderr, "Which agents do you want to connect?")
		for i, a := range detected {
			fmt.Fprintf(stderr, "  %d. %s (%s)\n", i+1, a.Name, a.Title)
		}
		idxs, err := askSelection(br, stderr, agentsPrompt, len(detected))
		if err != nil {
			return fail(stderr, err)
		}
		chosen = make([]agents.Agent, 0, len(idxs))
		for _, i := range idxs {
			chosen = append(chosen, detected[i])
		}
	}

	var selected []personChoice
	if *everyone {
		selected = people
	} else {
		for _, person := range people {
			yes, err := askPerson(br, stderr, person.line())
			if err != nil {
				return fail(stderr, err)
			}
			if yes {
				selected = append(selected, person)
			}
		}
	}
	if len(selected) == 0 {
		return fail(stderr, errors.New("no person chosen; nothing was created"))
	}
	var grantReqs []grantRequest
	for _, person := range selected {
		for _, pair := range person.pairs {
			grantReqs = append(grantReqs, grantRequest{
				Service: pair.service,
				Actor:   pair.actor,
			})
		}
	}

	if *dryRun {
		fmt.Fprintln(stdout, "dry run: nothing will be created or changed")
		for _, a := range chosen {
			fmt.Fprintf(stdout, "would connect %s (%s)\n", a.Name, a.Title)
		}
		for _, person := range selected {
			for _, pair := range person.pairs {
				fmt.Fprintf(stdout, "would grant %s\n", pair.label)
			}
		}
		return 0
	}

	ctx := context.Background()
	allConnected := true
	grantedReported := false
	for _, a := range chosen {
		id, token, err := client.createToken(tokenLabel(a.Name, tara.RealClock{}.Now()), grantReqs)
		if err != nil {
			allConnected = false
			reason := oneLine(redactSecrets(err.Error(), token, password))
			fmt.Fprintf(stdout, "%s: failed: %s\n", a.Name, reason)
			continue
		}
		if err := a.Install(ctx, env, grants.MCPURL, token); err != nil {
			allConnected = false
			reason := oneLine(redactSecrets(err.Error(), token, password))
			if rerr := client.revokeToken(id); rerr != nil {
				reason += " (the token could not be revoked)"
			}
			fmt.Fprintf(stdout, "%s: failed: %s\n", a.Name, reason)
			continue
		}
		if *everyone && !grantedReported {
			for _, person := range selected {
				fmt.Fprintf(stdout, "granted: %s\n", person.line())
			}
			grantedReported = true
		}
		fmt.Fprintf(stdout, "%s: connected\n", a.Name)
		if a.Note != "" {
			fmt.Fprintln(stdout, a.Note)
		}
		if a.Name == "codex" {
			fmt.Fprintln(stdout, "Shown once:")
			fmt.Fprintln(stdout, token)
		}
	}
	fmt.Fprintln(stdout, restartSentence)
	if !allConnected {
		return 1
	}
	return 0
}

// tokenLabel is the label of a token made for an agent: the agent's name and
// the time. The store refuses a label that was ever used, also by a revoked
// token, so the bare name would make a second run, or a retry after a failed
// install, impossible. The characters are those the dashboard accepts.
func tokenLabel(agent string, at time.Time) string {
	// The random tail keeps two labels made within one second apart; a failed
	// read leaves the tail empty and the store then refuses a real collision.
	var tail [2]byte
	_, _ = rand.Read(tail[:])
	return agent + " " + at.Format("2006-01-02 150405") + " " + hex.EncodeToString(tail[:])
}

// askPerson asks one yes/no question about a person. Enter, "y" and "yes"
// (any case) are yes; "n" and "no" are no; anything else asks the same
// question again.
func askPerson(br *bufio.Reader, stderr io.Writer, line string) (bool, error) {
	prompt := "Give the agents access to " + line + "? [Y/n] "
	for {
		fmt.Fprint(stderr, prompt)
		raw, err := readAnswerLine(br)
		if err != nil {
			fmt.Fprintln(stderr)
			return false, errors.New("no answer on standard input")
		}
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "", "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}

// askSelection asks one numbered question until a usable answer arrives. The
// prompt is written on every attempt, so an empty answer visibly asks again.
func askSelection(br *bufio.Reader, stderr io.Writer, prompt string, count int) ([]int, error) {
	for {
		fmt.Fprint(stderr, prompt)
		line, err := readAnswerLine(br)
		if err != nil {
			fmt.Fprintln(stderr)
			return nil, errors.New("no answer on standard input")
		}
		answer := strings.TrimSpace(line)
		if answer == "" {
			fmt.Fprintln(stderr, "please answer; an empty answer is not accepted")
			continue
		}
		idxs, ok := parseSelection(answer, count)
		if !ok {
			fmt.Fprintln(stderr, "please answer with numbers from the list, separated by spaces or commas, or all")
			continue
		}
		return idxs, nil
	}
}

// readAnswerLine reads one line of answers. A last line without a newline is
// returned; an end of input with no data left is an error.
func readAnswerLine(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		if len(line) == 0 {
			return "", err
		}
		return line, nil
	}
	return line, nil
}

// parseSelection turns "all" or a list of numbers separated by spaces or
// commas into zero-based indices in list order. Out-of-range numbers, words
// and empty selections are refused.
func parseSelection(answer string, count int) ([]int, bool) {
	if count <= 0 {
		return nil, false
	}
	if strings.EqualFold(answer, "all") {
		idxs := make([]int, count)
		for i := range idxs {
			idxs[i] = i
		}
		return idxs, true
	}
	parts := strings.FieldsFunc(answer, func(r rune) bool {
		return r == ' ' || r == ',' || r == '\t'
	})
	if len(parts) == 0 {
		return nil, false
	}
	chosen := make([]bool, count)
	any := false
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 1 || n > count {
			return nil, false
		}
		chosen[n-1] = true
		any = true
	}
	if !any {
		return nil, false
	}
	idxs := make([]int, 0, count)
	for i, ok := range chosen {
		if ok {
			idxs = append(idxs, i)
		}
	}
	return idxs, true
}

// oneLine keeps a failure reason on one output line.
func oneLine(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
	return strings.TrimSpace(s)
}

// redactSecrets removes any secret that a chatty error might echo.
func redactSecrets(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	return s
}
