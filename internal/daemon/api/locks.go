package api

// Lock order
//
// A goroutine that holds a lock on the left may take one to its right, never the
// other way round. Locks not named here are leaves: they are held for a few map
// reads or writes, and nothing else is taken or waited on under them.
//
//	sharingMu (RW)  outermost: a named client's whole call, or a change to sharing
//	                (session.search lets go of it while it reads the logs)
//	  -> wakeMu       one wake's ending at a time
//	       -> mailMu  released before the wake writes anything
//	  -> s.mu         Server's own state: running, stops, settling, children
//	       -> hub.mu  drive takes the run's use of the session (hub.held)
//	       -> w.mu    drive's w.takeOver
//	  -> sub.mu       a subscription starting a node
//	       -> hub.mu  to add the node to the session's subscribers
//	  -> idle.mu      an idle session's first write, for one Open at a time
//	       -> summaries.mu, w.mu  through sums.writer and the new writer
//	  -> w.mu         the single appender of one session's log
//	       -> topics.mu, roster.mu, sched.mu, the audit tap's mu
//	                  hub.changed runs under w.mu, after each entry. Each of those
//	                  only marks the session dirty and kicks its own loop without
//	                  blocking, and none of them may take w.mu, s.mu or hub.mu, or
//	                  write to any session, while it holds its own lock.
//
// Some consequences:
//   - Nothing may wait for a run, a subscriber or the network while holding s.mu,
//     hub.mu or w.mu: those are what every call goes through.
//   - A run's goroutine calls finishRun, runEnded and sched.runEnded with no lock
//     held, and they take what they need in the order above.
//   - Sleeping or retrying under one of these locks is wrong. idle.writer retries a
//     locked log between tries, not under idle.mu, and stops with its caller's ctx.
//
// In the daemon package, gatewayMoving (RW) is held around a read of config that
// pairs a gateway's key with its address, and taken for writing by a gateway's move.
// A Models snapshot's per-project read (configRead.once) is not a leaf: its first
// Do takes gatewayMoving for reading, unless the caller already holds it, so
// configRead.once -> gatewayMoving, and nothing holding gatewayMoving for writing may
// ask a snapshot. configSnapshot.mu is a leaf, let go before Do. A reader holding
// gatewayMoving can't take it again (RWMutex reads don't nest), which is why Provider
// reads through loadInHeld. The projects lock file (project.Store.exclusive)
// is taken only by writers of project records; reads take no lock.
