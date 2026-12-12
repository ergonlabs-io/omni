package peer

import (
	"bytes"
	"os"
	"strconv"
)

// Exec returns what a live process is running. The path is the kernel's link to the
// file the process executed.
func Exec(pid int) (Image, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	path, err := os.Readlink(dir + "/exe")
	if err != nil {
		return Image{}, err
	}
	args, err := os.ReadFile(dir + "/cmdline")
	if err != nil {
		return Image{}, err
	}
	env, err := os.ReadFile(dir + "/environ")
	if err != nil {
		return Image{}, err
	}
	return Image{Path: path, Args: nulList(args), Env: nulList(env)}, nil
}

func nulList(b []byte) []string {
	var out []string
	for _, f := range bytes.Split(bytes.TrimRight(b, "\x00"), []byte{0}) {
		if len(f) > 0 {
			out = append(out, string(f))
		}
	}
	return out
}
