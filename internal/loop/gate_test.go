package loop

import (
	"context"
	"strings"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/sessionlog"
)

// endedSub is a subscription that ends with no reason, as one does when the log it
// follows has closed cleanly.
type endedSub struct{}

func (endedSub) Entries() <-chan event.Entry {
	c := make(chan event.Entry)
	close(c)
	return c
}
func (endedSub) Err() error { return nil }

type endedLog struct{ Log }

func (endedLog) Subscribe(context.Context, uint64) (sessionlog.Subscription, error) {
	return endedSub{}, nil
}

// A log that ends without saying why is still an approval that can't be answered, and
// the error says so in words rather than wrapping nothing.
func TestAGateWhoseLogEndsWithNoErrorSaysSo(t *testing.T) {
	t.Parallel()
	_, err := Gate{Log: endedLog{}}.Wait(context.Background(), event.ApprovalRequest{ApprovalID: "apr_1"})
	if err == nil {
		t.Fatal("Wait returned no error")
	}
	if strings.Contains(err.Error(), "%!w") || !strings.Contains(err.Error(), "apr_1") {
		t.Fatalf("error = %q", err)
	}
}
