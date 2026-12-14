package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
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
	if err := checkOp(op); err != nil {
		return err
	}
	body, err := get(ctx, op.Client, endpoint, pathArgs, q, op.Subject.ID)
	if err != nil {
		return err
	}
	// UseNumber keeps every number as it was written: an id above 2^53 must
	// not be rounded into a different document.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		// The message is ours: the body is the portal's and is never repeated.
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	// The answer is one JSON value and nothing after it.
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return tara.Errf(tara.CodeUpstream, "unreadable answer")
	}
	return nil
}

// window returns [now - months, now] as "2006-01-02" strings.
// months is clamped to 1..120.
func window(now time.Time, months int) (from, to string) {
	months = min(max(months, minMonths), maxMonths)
	return firstOfMonthBack(now, months).Format(dateLayout), now.Format(dateLayout)
}

// firstOfMonthBack returns the day months months before now. Months are
// counted from the first of the month and the day is then clamped to the last
// day of the month it lands on, so that 31 March minus one month is 28 February
// and not 3 March.
func firstOfMonthBack(now time.Time, months int) time.Time {
	target := time.Date(now.Year(), now.Month()-time.Month(months), 1, 0, 0, 0, 0, now.Location())
	// The zero day of the next month is the last day of this one.
	last := time.Date(target.Year(), target.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return time.Date(target.Year(), target.Month(), min(now.Day(), last), 0, 0, 0, 0, now.Location())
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

	// Every window but the last one names the offset of the next one, so a
	// window grows with each whole item; the first window that is too big ends
	// the search.
	var window map[string]any
	fitted := 0
	for end := offset; end < total; end++ {
		candidate := listEnvelope(items[offset:end], total, offset)
		size, err := jsonSize(candidate)
		if err != nil {
			return nil, err
		}
		if size > max {
			break
		}
		window, fitted = candidate, end-offset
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
	if fitted == 0 {
		// The item at offset does not fit even alone. An envelope whose
		// next_offset equals its offset would never move forward.
		return nil, tara.Errf(tara.CodeUpstream, "item too large")
	}
	return window, nil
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
