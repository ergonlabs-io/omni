package api

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/tools"
)

// grantCapture is seeing what a browser showed: page text, pictures of pages, and web
// addresses whole. Only the local owner holds it, as part of everything. A paired
// phone, a peer, or any client given named grants doesn't: it gets the steps, as the
// log words them, never what was on the page.
const grantCapture = "capture.read"

// seesCaptures says whether this client gets captures and whole web addresses: only a
// person's own (person.go), never a process a session started.
func (c *conn) seesCaptures() bool { return c.may(grantCapture) && c.notAPerson(c.ctx) == "" }

// shown is an entry as this client may have it.
func (c *conn) shown(e event.Entry) event.Entry {
	if c.scoped() {
		e.Item = c.sharedItem(e.SessionID, e.Item)
	}

	if c.seesCaptures() {
		return e
	}
	e.Item = withoutCaptures(e.Item)
	return e
}

// shownApprovals is approvals as this client may have them.
func (c *conn) shownApprovals(reqs []event.ApprovalRequest) []event.ApprovalRequest {
	if (c.seesCaptures() && !c.scoped()) || len(reqs) == 0 {
		return reqs
	}
	out := make([]event.ApprovalRequest, 0, len(reqs))
	for _, r := range reqs {
		item := withoutCaptures(event.Item{ID: "approval", Version: event.Version, Body: r})
		if c.scoped() {
			item = c.sharedItem("", item)
		}
		if scrubbed, ok := item.Body.(event.ApprovalRequest); ok {
			out = append(out, scrubbed)
		}
	}
	return out
}

// withoutCaptures is an item with every capture it names left out and every web
// address in it scrubbed (event.ScrubURL), its user's and model's words included,
// as an address there can carry what a page did. An item that can't be read back
// whole becomes a notice saying so, rather than going out as it was.
func withoutCaptures(item event.Item) event.Item {
	raw, err := event.Marshal(item)
	if err != nil {
		return capturesLeftOut(item)
	}
	var out event.Item
	// A typed text is withheld wherever a browser_type call is in the item: in a
	// tool call, and in the model's own copy of its response.
	if err := json.Unmarshal(event.ScrubJSON(event.WithholdTypedDeep(raw)), &out); err != nil {
		return capturesLeftOut(item)
	}
	if call, ok := out.Body.(event.ToolCall); ok {
		call.Capture = nil
		call.Images = slices.DeleteFunc(slices.Clone(call.Images), func(img event.Image) bool { return img.Capture })
		if len(call.Images) == 0 {
			call.Images = nil
		}
		out.Body = call
	}
	if req, ok := out.Body.(event.ApprovalRequest); ok && req.Subject.Consequence != nil {
		// The exact values a step uses are a capture, which this client can't read.
		c := *req.Subject.Consequence
		c.Detail = nil
		req.Subject.Consequence = &c
		out.Body = req
	}
	return out
}

func capturesLeftOut(item event.Item) event.Item {
	return event.Item{ID: item.ID, Version: event.Version, Body: event.Notice{Level: "warn", Code: NoticeCaptureLeftOut,
		Text: "this entry is left out, as omni couldn't be sure it holds nothing a browser showed"}}
}

// sessionReadCapture is a person asking to see one capture. Only a capture the
// session's own log names is found, so a fork can't read its parent's.
func (c *call) sessionReadCapture(p ReadCaptureParams) (ReadCaptureResult, error) {
	meta, err := c.s.cfg.Sessions.Get(c.ctx, p.SessionID)
	if err != nil {
		return ReadCaptureResult{}, err
	}
	named := false
	err = c.historyFrom(meta, 0, func(e event.Entry) error {
		if call, ok := e.Item.Body.(event.ToolCall); ok {
			if call.Capture != nil && call.Capture.SHA256 == p.SHA256 && call.Capture.Session == meta.ID {
				named = true
			}
			for _, img := range call.Images {
				if img.Capture && img.SHA256 == p.SHA256 && img.Session == meta.ID {
					named = true
				}
			}
		}
		if req, ok := e.Item.Body.(event.ApprovalRequest); ok && req.Subject.Consequence != nil {
			// What a step would use, exactly, is kept for the person asked.
			if d := req.Subject.Consequence.Detail; d != nil && d.SHA256 == p.SHA256 && d.Session == meta.ID {
				named = true
			}
		}
		if named {
			return errReadFull
		}
		return nil
	})
	if err != nil && !errors.Is(err, errReadFull) {
		return ReadCaptureResult{}, err
	}
	if !named || c.s.cfg.SessionFiles == "" {
		return ReadCaptureResult{Gone: true}, nil
	}
	data, ok := tools.LoadCapture(c.s.cfg.SessionFiles, meta.ID, event.Capture{SHA256: p.SHA256, Session: meta.ID})
	if !ok {
		return ReadCaptureResult{Gone: true}, nil
	}
	return ReadCaptureResult{Data: data}, nil
}
