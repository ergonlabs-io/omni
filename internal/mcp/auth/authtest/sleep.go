package authtest

import "time"

// sleep: poll interval of the sign-in wait, which gives up after 20000 turns
func sleep() { time.Sleep(time.Millisecond) }
