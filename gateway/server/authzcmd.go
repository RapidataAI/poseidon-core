package server

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/RapidataAI/poseidon-core/gateway/internal/authz"
	"github.com/RapidataAI/poseidon-core/pkg/moduleapi"
)

// authzCommand runs "authz lint [--modules a,b,c] <dir>": exit 1 and one line per problem in dir's roles
// and bindings, checked against core's permissions and the named modules' (every compiled one by default).
func authzCommand(args []string, modules []moduleapi.Module, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "lint" {
		fmt.Fprintln(stderr, "usage: authz lint [--modules a,b,c] <dir>")
		return 2
	}
	fl := flag.NewFlagSet("authz lint", flag.ContinueOnError)
	fl.SetOutput(stderr)
	only := fl.String("modules", "", "ids of the modules the deployment enables, comma-separated (default: all)")
	restricted := fl.String("restricted", "", "gateway.authz.restricted as JSON")
	if err := fl.Parse(args[1:]); err != nil || fl.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: authz lint [--modules a,b,c] [--restricted JSON] <dir>")
		return 2
	}
	manifests, err := lintManifests(modules, *only)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	catalog, err := authz.BuildCatalog(authz.CorePermissions, manifests)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	r, err := authz.ParseRestricted(*restricted)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	problems := []string{}
	for _, p := range catalog.Restrict(r) {
		problems = append(problems, "restricted: "+p.String())
	}
	found, err := authz.Lint(os.DirFS(fl.Arg(0)), catalog)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	problems = append(problems, found...)
	for _, line := range problems {
		fmt.Fprintln(stdout, line)
	}
	if len(problems) > 0 {
		return 1
	}
	return 0
}

func lintManifests(modules []moduleapi.Module, only string) ([]moduleapi.Manifest, error) {
	var want []string
	for id := range strings.SplitSeq(only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			want = append(want, id)
		}
	}
	var out []moduleapi.Manifest
	for _, m := range modules {
		man := m.Manifest()
		if len(want) == 0 || slices.Contains(want, man.ID) {
			out = append(out, man)
		}
	}
	for _, id := range want {
		if !slices.ContainsFunc(out, func(m moduleapi.Manifest) bool { return m.ID == id }) {
			return nil, fmt.Errorf("--modules names %s, which this gateway does not compile in", id)
		}
	}
	return out, nil
}
