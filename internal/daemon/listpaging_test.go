package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/ergonlabs-io/omni/internal/daemon/api"
	"github.com/ergonlabs-io/omni/internal/event"
)

// A page's cursor is a place in the listing, so deleting the session it names between
// pages doesn't end the listing: the next page starts where that session was.
func TestSessionListPagesOnAfterTheCursorSessionIsDeleted(t *testing.T) {
	d := newRetentionDaemonKeeping(t, nil)
	for _, id := range []event.SessionID{"ses_a", "ses_b", "ses_c"} {
		d.session(t, nativeMeta(id), false, ended())
		time.Sleep(2 * time.Millisecond) // sleep: sessions made in one millisecond share a creation time, and the test wants it to order them
	}

	first := nativeCall[api.ListSessionsResult](t, d.c, "session.list", api.ListSessionsParams{Limit: 1})
	if len(first.Sessions) != 1 || first.NextCursor == "" {
		t.Fatalf("first page %+v", first)
	}
	nativeCall[api.Empty](t, d.c, "session.delete", api.SessionRef{SessionID: first.Sessions[0].ID})

	var got []event.SessionID
	for cursor := first.NextCursor; cursor != ""; {
		page := nativeCall[api.ListSessionsResult](t, d.c, "session.list", api.ListSessionsParams{Limit: 1, Cursor: cursor})
		for _, s := range page.Sessions {
			got = append(got, s.ID)
		}
		cursor = page.NextCursor
	}
	if want := []event.SessionID{"ses_b", "ses_c"}; !slices.Equal(got, want) {
		t.Errorf("after deleting %s the rest were %v, want %v", first.Sessions[0].ID, got, want)
	}
}
