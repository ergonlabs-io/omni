package bridge

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ergonlabs-io/omni/internal/event"
	"github.com/ergonlabs-io/omni/internal/loop"
)

type noticeSession struct {
	waiting
	notice string
}

func (s noticeSession) Send(context.Context, event.ToolCallID, json.RawMessage, loop.MessageInput) (string, loop.Posted, error) {
	return "msg_test", loop.Posted{To: "broad/questioner", Remote: true, ArtifactContentNotice: s.notice}, nil
}

func TestSendToolReportsArtifactContentNotice(t *testing.T) {
	for _, notice := range []string{"", "Only the artifact reference was sent to broad because its older omni cannot receive artifact content; update omni on broad to receive the content."} {
		result := invoke(t, noticeSession{notice: notice}, "send_message", `{"to":"broad/questioner","text":"An answer.","type":"answer","reply_to":"question"}`)
		var got map[string]json.RawMessage
		if result.IsError || json.Unmarshal([]byte(texts(result)), &got) != nil {
			t.Fatalf("tool result: %+v", result)
		}
		if notice == "" {
			if _, ok := got["artifact_content_notice"]; ok {
				t.Fatalf("unexpected notice: %s", texts(result))
			}
		} else {
			var value string
			if err := json.Unmarshal(got["artifact_content_notice"], &value); err != nil || value != notice {
				t.Fatalf("notice lost: %s", texts(result))
			}
		}
	}
}
