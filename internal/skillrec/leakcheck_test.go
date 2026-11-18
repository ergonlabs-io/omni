package skillrec

import (
	"strings"
	"testing"
)

// The no-literal check must see the account's digits in every form a leak could take,
// and pass over only the fields that hold digits by chance.
func TestTheDigitsCheckSeesLeaksButNotChanceFields(t *testing.T) {
	for _, leak := range []string{
		`{"name":"BRK%2D4821%2D7731"}`, `{"name":"•4821"}`, `{"name":"48217731"}`, `{"name":"BRK4821"}`, `{"name":"x.4821"}`,
		`{"id":"rec_1","name":"Brokerage 4821"}`,
	} {
		if !strings.Contains(withoutChanceFields(leak), "4821") {
			t.Errorf("a leak got past: %s", leak)
		}
	}
	for _, fine := range []string{
		`{"id":"rec_a4821b","started_at":"2026-11-14T15:00:00.482100Z","t_ms":4821}`,
		"{\n  \"events\": [{\"value_hmac\": \"04821ff\", \"wait_ms\": 4821, \"id_hmac\": \"4821\"}]\n}",
	} {
		if strings.Contains(withoutChanceFields(fine), "4821") {
			t.Errorf("a chance field was read as a leak: %s", fine)
		}
	}
}
