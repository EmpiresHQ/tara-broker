package taratest

import (
	"context"
	"testing"

	"github.com/EmpiresHQ/tara-broker/tara"
)

func TestFakeConfirmedRequiresWriteAuthority(t *testing.T) {
	b := NewFakeBroker(connectedHealth())
	fnCalled, confirmCalled, dispatchCalled := false, false, false
	_, _, err := b.Run(context.Background(), "health", "", tara.RunHooks{
		ToolName: "confirm_tool", Write: false, Confirmed: true,
		Confirm: func(tara.Actor, tara.Actor, any) (bool, error) {
			confirmCalled = true
			return true, nil
		},
		Dispatch: func(context.Context, *tara.Op) (any, error) {
			dispatchCalled = true
			return "sent", nil
		},
	}, func(context.Context, *tara.Op) (any, error) {
		fnCalled = true
		return "preview", nil
	})
	if err == nil || tara.CodeOf(err) != tara.CodeBadRequest ||
		err.Error() != "bad_request: confirmed operation requires write authority" {
		t.Fatalf("error = %v, want write-authority refusal", err)
	}
	if fnCalled || confirmCalled || dispatchCalled {
		t.Fatal("an unauthorized confirmed operation ran a step")
	}
}
