package main

import (
	"fmt"
	"os"
	"strings"

	"go.senan.xyz/taglib"
)

func main() {
	args := os.Args[1:]
	clear := false
	if len(args) > 0 && args[0] == "--clear" {
		clear = true
		args = args[1:]
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: tagset [--clear] <file> KEY=VALUE [KEY=VALUE ...]")
		os.Exit(2)
	}
	tags := map[string][]string{}
	for _, kv := range args[1:] {
		i := strings.Index(kv, "=")
		if i <= 0 {
			fmt.Fprintf(os.Stderr, "bad tag %q (want KEY=VALUE)\n", kv)
			os.Exit(2)
		}
		key, val := kv[:i], kv[i+1:]
		tags[key] = append(tags[key], val)
	}
	opts := taglib.WriteOption(0)
	if clear {
		opts = taglib.Clear
	}
	for _, p := range []string{args[0]} {
		if err := taglib.WriteTags(p, tags, opts); err != nil {
			fmt.Fprintf(os.Stderr, "WriteTags %s: %v\n", p, err)
			os.Exit(1)
		}
		fmt.Println("tagged", p)
	}
}
