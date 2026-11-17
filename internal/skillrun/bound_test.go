package skillrun

import "testing"

// A practice site started again on another port is still the site the account was
// bound on: the identity check uses the recorded origin, given explicitly, while the
// browser goes to the live one.
func TestIdentityChecksTheBoundOriginNotTheLiveOne(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	recorded, live := "http://127.0.0.1:5", "http://127.0.0.1:9"
	p := portfolioPlan()
	p.Identity.Account.IDHMAC = IdentityHMAC(key, recorded, "prj_a", personAccount)
	o := Options{Key: key, Scope: "prj_a", Origins: map[string]string{LogicalOrigin: live}, Bound: map[string]string{LogicalOrigin: recorded}}
	in := &interp{p: p, o: o, url: live + "/accounts/" + personAccount}
	if err := in.checkIdentity("s1"); err != nil {
		t.Fatalf("the account bound on the recorded origin wasn't recognised on the live one: %v", err)
	}
	if got := in.template("/accounts/" + personAccount); got != "/accounts/{account}" {
		t.Fatalf("template: %s", got)
	}
	// The old port is not one of the run's sites, whoever holds it now.
	in = &interp{p: p, o: o, url: recorded + "/accounts/" + personAccount}
	if err := in.checkIdentity("s1"); err == nil {
		t.Fatal("the recorded origin was driven in place of the live one")
	}
	// Without the binding origin, the live origin's HMAC is a different account.
	o.Bound = nil
	in = &interp{p: p, o: o, url: live + "/accounts/" + personAccount}
	if err := in.checkIdentity("s1"); err == nil {
		t.Fatal("an HMAC bound elsewhere matched")
	}
}
