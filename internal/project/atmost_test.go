package project

import (
	"slices"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
)

func TestAtMostNeverGivesMoreThanWasApproved(t *testing.T) {
	rw := func(p string) event.Folder { return event.Folder{Path: p, Access: event.AccessRW} }
	ro := func(p string) event.Folder { return event.Folder{Path: p, Access: event.AccessRO} }
	name := func(p string) event.Folder { return event.Folder{Path: p, Access: event.AccessName} }
	for _, tc := range []struct {
		why                 string
		now, approved, want []event.Folder
	}{
		{"the same", []event.Folder{rw("/a"), ro("/a/b")}, []event.Folder{rw("/a"), ro("/a/b")}, []event.Folder{rw("/a"), ro("/a/b")}},
		{"a new folder", []event.Folder{rw("/a"), ro("/x")}, []event.Folder{rw("/a")}, []event.Folder{rw("/a")}},
		{"read became write", []event.Folder{rw("/a")}, []event.Folder{ro("/a")}, []event.Folder{ro("/a")}},
		{"taken away since", []event.Folder{ro("/a")}, []event.Folder{rw("/a")}, []event.Folder{ro("/a")}},
		{"gone since", []event.Folder{}, []event.Folder{rw("/a")}, []event.Folder{}},
		{"a read-only place was opened", []event.Folder{rw("/a"), rw("/a/b")}, []event.Folder{rw("/a"), ro("/a/b")}, []event.Folder{rw("/a"), ro("/a/b")}},
		{"a read-only place was dropped", []event.Folder{rw("/a")}, []event.Folder{rw("/a"), ro("/a/b")}, []event.Folder{rw("/a"), ro("/a/b")}},
		{"a held name was dropped", []event.Folder{rw("/a")}, []event.Folder{rw("/a"), name("/a/.env")}, []event.Folder{rw("/a"), name("/a/.env")}},
		{"a held name was opened", []event.Folder{rw("/a"), rw("/a/.env")}, []event.Folder{rw("/a"), name("/a/.env")}, []event.Folder{rw("/a"), name("/a/.env")}},
		{"narrowed to a part", []event.Folder{rw("/a/b")}, []event.Folder{rw("/a")}, []event.Folder{rw("/a/b")}},
	} {
		if got := AtMost(tc.now, tc.approved); !slices.Equal(got, tc.want) {
			t.Errorf("%s: AtMost(%v, %v) = %v, want %v", tc.why, tc.now, tc.approved, got, tc.want)
		}
	}
}
