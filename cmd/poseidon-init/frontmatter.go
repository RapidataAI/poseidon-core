package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/RapidataAI/poseidon-core/pkg/packs"
)

// frontmatterFields are the keys `poseidon-init frontmatter` prints, read as the gateway reads them.
var frontmatterFields = map[string]func(packs.Frontmatter) string{
	"description":        func(fm packs.Frontmatter) string { return fm.Description },
	packs.OutputStyleKey: func(fm packs.Frontmatter) string { return fm.OutputStyle },
}

// runFrontmatterCmd is poseidon-init frontmatter <key> <file>...: "<file>\t<value>" for each file whose frontmatter
// sets key, the value on one line; exit 1 when none does.
func runFrontmatterCmd(args []string, out io.Writer) int {
	var field func(packs.Frontmatter) string
	if len(args) >= 2 {
		field = frontmatterFields[args[0]]
	}
	if field == nil {
		fmt.Fprintln(os.Stderr, "usage: poseidon-init frontmatter <description|output-style> <file>...")
		return 2
	}
	code := 1
	for _, path := range args[1:] {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		v := strings.Join(strings.Fields(field(packs.ParseFrontmatter(string(b)))), " ")
		if v != "" && !strings.ContainsAny(path, "\t\n") {
			fmt.Fprintf(out, "%s\t%s\n", path, v)
			code = 0
		}
	}
	return code
}
