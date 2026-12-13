package loop

import (
	"strings"
	"testing"
)

func TestStyleChangeWording(t *testing.T) {
	t.Parallel()
	for from, want := range map[string]string{"anthropic": "is an anthropic session", "xai": "is a xai session"} {
		if msg := StyleChange("ses_1", from, "other").Error(); !strings.Contains(msg, want) {
			t.Errorf("%q lacks %q", msg, want)
		}
	}
}
