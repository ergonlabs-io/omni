package peerproto

// For compat_test.go, in package peerproto_test so it can run a real relay: what a
// build speaking other protocol versions would seal and open with. A simulated later
// version uses v1's layout with its own version byte.

func SetSenderVersions(s *Sender, vs []uint8)     { s.versions = vs }
func SetReceiverVersions(r *Receiver, vs []uint8) { r.versions = vs }
