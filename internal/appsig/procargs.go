package appsig

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// procArgs reads kern.procargs2: argc as a 32-bit integer, the executable's path, NUL
// padding, then argc arguments and the environment, each NUL-terminated.
func procArgs(raw []byte) (args, env []string, err error) {
	bad := errors.New("its command line can't be read")
	if len(raw) < 4 {
		return nil, nil, bad
	}
	argc := int(binary.NativeEndian.Uint32(raw))
	rest := raw[4:]
	i := bytes.IndexByte(rest, 0)
	if i < 0 {
		return nil, nil, bad
	}
	rest = rest[i:]
	for len(rest) > 0 && rest[0] == 0 {
		rest = rest[1:]
	}
	for len(rest) > 0 {
		j := bytes.IndexByte(rest, 0)
		if j < 0 {
			j = len(rest)
		}
		word := string(rest[:j])
		rest = rest[min(j+1, len(rest)):]
		if len(args) < argc {
			args = append(args, word)
			continue
		}
		if word == "" {
			break
		}
		env = append(env, word)
	}
	if argc < 1 || len(args) != argc {
		return nil, nil, bad
	}
	return args, env, nil
}
