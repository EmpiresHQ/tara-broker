package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"sort"
	"time"

	"github.com/EmpiresHQ/tara-broker/service"
	"github.com/EmpiresHQ/tara-broker/tara"
)

const (
	// dateLayout is the date format the portal's list endpoints take.
	dateLayout = "2006-01-02"
	// listLimit is how many bytes one list envelope may take. The rest of
	// tara.ResultLimit is room for the router's own envelope.
	listLimit = tara.ResultLimit - 2048
	// minMonths and maxMonths are the window a tool may ask for.
	minMonths = 1
	maxMonths = 120
	// defaultMonths is how far back the prescriptions tool reads when the
	// agent names no window.
	defaultMonths = 12
	// prescriptionRequestTypes are the prescriptions the tool reads: written
	// and sold.
	prescriptionRequestTypes = "SOLD,WRITTEN"
	// noArgumentsSchema is the input schema of a tool that takes no arguments.
	// It still declares an object with no properties, so that every key an
	// agent sends is refused.
	noArgumentsSchema = `{
		"type": "object",
		"properties": {},
		"additionalProperties": false
	}`
)

// Tools returns the tools this plugin offers an agent, in a fixed order.
func (s *Service) Tools() []service.Tool {
	return []service.Tool{
		whoamiTool(),
		appointmentsTool(),
		referralsTool(),
		prescriptionsTool(),
		historyTool(),
		recordTool(),
		immunizationsTool(),
		benefitsTool(),
		dentalTool(),
		workTool(),
		profileTool(),
		certificatesTool(),
		overviewTool(),
		servicesTool(),
		providersTool(),
		slotsTool(),
		careTeamTool(),
	}
}

// checkOp rejects an operation that cannot be carried out. A tool needs an
// agent-mode client and the verified subject it acts for: every request is
// made for that subject, so there is nothing sensible to do without one.
func checkOp(op *tara.Op) error {
	if op == nil || op.Client == nil {
		return tara.Errf(tara.CodeBadRequest, "no operation")
	}
	if op.Subject.ID == "" {
		return tara.Errf(tara.CodeBadRequest, "operation has no subject")
	}
	return nil
}

// fetch GETs an endpoint as the operation's subject and decodes the JSON into v.
func fetch(ctx context.Context, op *tara.Op, endpoint string, pathArgs map[string]string, q url.Values, v any) error {
	body, err := fetchRaw(ctx, op, endpoint, pathArgs, q)
	if err != nil {
		return err
	}
	return decodeOne(body, v)
}

// fetchRaw GETs an endpoint as the operation's subject and returns the
// answer body without decoding it.
func fetchRaw(ctx context.Context, op *tara.Op, endpoint string, pathArgs map[string]string, q url.Values) ([]byte, error) {
	if err := checkOp(op); err != nil {
		return nil, err
	}
	return get(ctx, op.Client, endpoint, pathArgs, q, op.Subject.ID)
}

// hasDuplicateJSONKeys reports whether body contains a JSON object with a
// key repeated within that object. encoding/json turns an object into a map
// by silently keeping the last value, so ambiguous evidence has to be seen in
// the token stream before that conversion. A malformed body reports false:
// the ordinary decoder is the one that refuses it.
func hasDuplicateJSONKeys(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	// Keep numbers as written, like decodeOne: a float64 overflow must not
	// stop the token walk before a later duplicate key is seen.
	dec.UseNumber()
	type objectKeys struct {
		seen      map[string]struct{}
		expectKey bool
	}
	var stack []*objectKeys // nil entries mark arrays
	for {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				stack = append(stack, &objectKeys{seen: map[string]struct{}{}, expectKey: true})
			case '[':
				stack = append(stack, nil)
			case '}', ']':
				stack = stack[:len(stack)-1]
				if n := len(stack); n > 0 && stack[n-1] != nil {
					stack[n-1].expectKey = true
				}
			}
			continue
		}
		if n := len(stack); n > 0 && stack[n-1] != nil {
			top := stack[n-1]
			if top.expectKey {
				key, ok := token.(string)
				if !ok {
					continue
				}
				if _, duplicate := top.seen[key]; duplicate {
					return true
				}
				top.seen[key] = struct{}{}
				top.expectKey = false
				continue
			}
			top.expectKey = true
		}
	}
}

// decodeOne decodes one JSON value from the portal into v and refuses a
// malformed answer or data after it. UseNumber keeps every number as it was
// written: an id above 2^53 must not be rounded into a different document. The
// message is ours: the body is the portal's and is never repeated.
func decodeOne(body []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return errUnreadableAnswer()
	}
	// The answer is one JSON value and nothing after it.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errUnreadableAnswer()
	}
	return nil
}

// answerShape is the JSON shape a call's answer must have.
type answerShape int

const (
	// shapeAny accepts any value, null included, as long as the answer holds a
	// result at all. It is the shape of an answer whose content changes with
	// the portal's decision, like the dental prosthesis benefit.
	shapeAny answerShape = iota
	// shapeObject requires a JSON object.
	shapeObject
	// shapeList requires a JSON array.
	shapeList
)

// portalCall is one portal call of a tool whose result holds the answer of
// every call under the endpoint's name.
type portalCall struct {
	endpoint string
	query    url.Values  // nil: no query parameters
	paths    []string    // nil: keep the answer as the portal sent it
	shape    answerShape // the shape the answer must have to be usable
	// whole is true for an endpoint whose answer is the object itself and
	// not wrapped in a result key, like current-user.
	whole bool
	// perItem, when not nil, maps every element of a list answer; the call's
	// shape must be shapeList.
	perItem func(any) any
	// observe, when not nil, receives the validated result of this call as a
	// side channel for verified evidence; it never changes the result.
	observe func(*tara.Op, any)
}

// collectResults runs the portal calls of one tool and returns one object with
// one key per call, named after the endpoint. Such a result is not paged:
// whatever the calls answered is returned whole or not at all.
//
// A call the portal refuses with 404 keeps its key with an error and the other
// answers are still returned, so that one missing document does not hide the
// rest. A 401 or 403 is classified by the core as resource_denied or a dead
// session; a refused resource keeps its key with an error in the same way, and
// any other code still fails the whole tool with that error, unchanged.
func collectResults(ctx context.Context, op *tara.Op, calls ...portalCall) (any, error) {
	result := make(map[string]any, len(calls))
	for _, call := range calls {
		var value any
		var present bool
		var err error
		var ambiguous bool
		if call.whole {
			value, present, err = fetchBody(ctx, op, call.endpoint, call.query)
		} else if call.observe != nil {
			value, present, ambiguous, err = fetchResultRaw(ctx, op, call.endpoint, call.query)
		} else {
			value, present, err = fetchResult(ctx, op, call.endpoint, call.query)
		}
		if err != nil {
			// Only an expiry sentinel converted to a live resource denial is
			// a confirmed refusal; a raw 404 keeps its projection and never
			// records refusal evidence.
			wasExpiry := errors.Is(err, tara.ErrMaybeExpired) || errors.Is(err, tara.ErrExpired)
			err = op.Refusal(ctx, err)
			if tara.CodeOf(err) != tara.CodeResourceDenied {
				return nil, err
			}
			if wasExpiry && call.endpoint == "practitioner" {
				_ = tara.ReportPractitionerRefusal(op.Client)
			}
			result[call.endpoint] = map[string]any{"error": string(tara.CodeResourceDenied)}
			continue
		}
		if !present || !call.shape.accepts(value) {
			// Projecting an answer of the wrong shape would hand the agent an
			// empty object or list the portal never sent.
			return nil, errUnreadableAnswer()
		}
		if call.observe != nil && !ambiguous {
			call.observe(op, value)
		}
		if call.perItem != nil {
			list, ok := value.([]any)
			if !ok {
				return nil, errUnreadableAnswer()
			}
			projected := make([]any, len(list))
			for i, item := range list {
				projected[i] = call.perItem(item)
			}
			value = projected
		}
		if call.paths == nil {
			result[call.endpoint] = value
			continue
		}
		result[call.endpoint] = pick(value, call.paths...)
	}

	// A tool that makes several calls is not paged, so its result must fit in
	// one answer or be refused whole. The result is a map built here, so this
	// measures exactly what the agent would receive.
	size, err := jsonSize(result)
	if err != nil {
		return nil, err
	}
	if size > listLimit {
		return nil, tara.Errf(tara.CodeUpstream, "result too large")
	}
	return result, nil
}

// accepts reports whether value has the shape s requires.
func (s answerShape) accepts(value any) bool {
	switch s {
	case shapeList:
		_, ok := value.([]any)
		return ok
	case shapeObject:
		_, ok := value.(map[string]any)
		return ok
	default:
		return true
	}
}

// errUnreadableAnswer is the answer to an answer that names no usable value.
// The message is ours: the portal's text is never repeated.
func errUnreadableAnswer() error {
	return tara.Errf(tara.CodeUpstream, "unreadable answer")
}

// fetchResult GETs a declared endpoint as the operation's subject and returns
// the value of the answer's result. The second result is false when the answer
// holds no result key at all: a missing result names nothing, while a result
// that is there and null is a value the portal chose to send. Numbers keep the
// digits the portal wrote.
func fetchResult(ctx context.Context, op *tara.Op, endpoint string, q url.Values) (any, bool, error) {
	value, present, _, err := fetchResultRaw(ctx, op, endpoint, q)
	return value, present, err
}

// fetchResultRaw is fetchResult plus whether the raw answer repeats a JSON
// object key anywhere, checked before the body is decoded into a map. The
// decoded value is still the last value the portal wrote, so projections stay
// unchanged; callers that need trustworthy evidence refuse or skip it.
func fetchResultRaw(ctx context.Context, op *tara.Op, endpoint string, q url.Values) (value any, present, ambiguous bool, err error) {
	body, err := fetchRaw(ctx, op, endpoint, nil, q)
	if err != nil {
		return nil, false, false, err
	}
	ambiguous = hasDuplicateJSONKeys(body)
	var answer map[string]any
	if err := decodeOne(body, &answer); err != nil {
		return nil, false, false, err
	}
	value, present = answer["result"]
	return value, present, ambiguous, nil
}

// fetchBody GETs a declared endpoint as the operation's subject and returns the
// whole answer object. It is for the endpoints whose answer is the object
// itself and not wrapped in a result key, like current-user. The second result
// is false when the answer is null: a null body names no object.
func fetchBody(ctx context.Context, op *tara.Op, endpoint string, q url.Values) (any, bool, error) {
	var answer map[string]any
	if err := fetch(ctx, op, endpoint, nil, q, &answer); err != nil {
		return nil, false, err
	}
	if answer == nil {
		return nil, false, nil
	}
	return answer, true, nil
}

// window returns [now - months, now] as "2006-01-02" strings.
// months is clamped to 1..120.
func window(now time.Time, months int) (from, to string) {
	months = min(max(months, minMonths), maxMonths)
	return firstOfMonthBack(now, months).Format(dateLayout), now.Format(dateLayout)
}

// firstOfMonthBack returns the day months months before now.
func firstOfMonthBack(now time.Time, months int) time.Time {
	return addMonths(now, -months)
}

// addMonths returns the day months months after t, or before it when months is
// negative. The day is clamped to the last day of the month it lands on, so
// that 31 March minus one month is 28 February and not 3 March.
func addMonths(t time.Time, months int) time.Time {
	target := time.Date(t.Year(), t.Month()+time.Month(months), 1, 0, 0, 0, 0, t.Location())
	// The zero day of the next month is the last day of this one.
	last := time.Date(target.Year(), target.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(target.Year(), target.Month(), min(t.Day(), last), 0, 0, 0, 0, t.Location())
}

// listResult builds the list envelope: items[offset:], as many whole items
// as fit in max bytes of JSON.
func listResult(items []any, offset, max int) (map[string]any, error) {
	total := len(items)
	if offset < 0 || offset > total {
		return nil, errOffsetOutOfRange()
	}
	if offset == total {
		// Nothing is left to read: the empty tail is the whole list.
		return listEnvelope(nil, total, offset), nil
	}

	// The last window drops next_offset, so it can be the one that fits even
	// when the window before it did not.
	rest := listEnvelope(items[offset:], total, offset)
	size, err := jsonSize(rest)
	if err != nil {
		return nil, err
	}
	if size <= max {
		return rest, nil
	}

	// Every earlier window names the offset of the next one, so its encoded
	// size grows with each whole item. Search for the first prefix that does
	// not fit; the one before it is the largest that does.
	remaining := total - offset
	var searchErr error
	firstTooBig := sort.Search(remaining-1, func(i int) bool {
		length := i + 1
		candidate := listEnvelope(items[offset:offset+length], total, offset)
		size, err := jsonSize(candidate)
		if err != nil {
			searchErr = err
			return true
		}
		return size > max
	})
	if searchErr != nil {
		return nil, searchErr
	}
	if firstTooBig == 0 {
		// The item at offset does not fit even alone. An envelope whose
		// next_offset equals its offset would never move forward.
		return nil, tara.Errf(tara.CodeUpstream, "item too large")
	}
	return listEnvelope(items[offset:offset+firstTooBig], total, offset), nil
}

// listEnvelope is the envelope of contracts section 7 for a window of whole
// items that starts at offset.
func listEnvelope(items []any, total, offset int) map[string]any {
	if items == nil {
		items = []any{}
	}
	next := offset + len(items)
	envelope := map[string]any{
		"items":    items,
		"total":    total,
		"offset":   offset,
		"complete": next == total,
	}
	if next < total {
		envelope["next_offset"] = next
	}
	return envelope
}

// jsonSize is the number of bytes v takes as JSON.
func jsonSize(v any) (int, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return 0, tara.Errf(tara.CodeUpstream, "item is not JSON")
	}
	return len(encoded), nil
}

// errOffsetOutOfRange is the answer to an offset that cannot be honoured.
func errOffsetOutOfRange() error {
	return tara.Errf(tara.CodeBadRequest, "offset out of range")
}
