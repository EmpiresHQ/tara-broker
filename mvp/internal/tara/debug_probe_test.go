//go:build probe

package tara

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestDebugPollQR is a manual probe: it starts a QR login against the live TARA
// and prints raw answers, so endpoint behaviour can be re-checked after TARA
// changes something. Run with:
//
//	go test -tags probe -run TestDebugPollQR -v ./internal/tara
func TestDebugPollQR(t *testing.T) {
	ctx := context.Background()
	f, p, err := Begin(ctx, "health", ModeQR)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	fmt.Printf("pending: mode=%s token=%q link=%q\n", p.Mode, p.SessionToken, p.DeviceLink)
	time.Sleep(time.Second)
	status, link, err := f.PollOnce(ctx)
	fmt.Printf("poll: status=%s err=%v link=%s\n", status, err, truncate(link, 120))
}
