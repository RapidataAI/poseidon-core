package authz

import (
	"bytes"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/RapidataAI/poseidon-core/api/v1alpha1"
)

// CodeInvalid is a document that does not decode as its kind.
const CodeInvalid = "invalid"

var docSeparator = regexp.MustCompile(`(?m)^---\s*$`)

type linted struct {
	file string
	role *v1alpha1.PoseidonRole
	bind *v1alpha1.PoseidonRoleBinding
}

// Lint checks every PoseidonRole and PoseidonRoleBinding in the YAML files under dir against c, as admission
// would, and returns one line per problem: "file: kind/name: code: message". Other kinds are skipped.
func Lint(fsys fs.FS, c *Catalog) ([]string, error) {
	var out []string
	var docs []linted
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml") {
			return err
		}
		raw, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		for _, doc := range docSeparator.Split(string(raw), -1) {
			l, problem := decode(path, []byte(doc))
			if problem != "" {
				out = append(out, problem)
			} else if l.role != nil || l.bind != nil {
				docs = append(docs, l)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	valid := map[string]bool{}
	for _, d := range docs {
		if d.role == nil {
			continue
		}
		problems := c.ValidateRole(d.role)
		valid[d.role.Name] = len(problems) == 0
		out = append(out, lines(d.file, "PoseidonRole/"+d.role.Name, problems)...)
	}
	for _, d := range docs {
		if d.bind != nil {
			problems := c.ValidateBinding(d.bind, func(name string) bool { return valid[name] })
			out = append(out, lines(d.file, "PoseidonRoleBinding/"+d.bind.Name, problems)...)
		}
	}
	slices.Sort(out)
	return out, nil
}

func decode(path string, doc []byte) (linted, string) {
	if len(bytes.TrimSpace(doc)) == 0 {
		return linted{}, ""
	}
	var probe struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Metadata   struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := yaml.Unmarshal(doc, &probe); err != nil || probe.APIVersion != v1alpha1.GroupVersion.String() {
		return linted{}, ""
	}
	l := linted{file: path}
	var target any
	switch probe.Kind {
	case "PoseidonRole":
		l.role = &v1alpha1.PoseidonRole{}
		target = l.role
	case "PoseidonRoleBinding":
		l.bind = &v1alpha1.PoseidonRoleBinding{}
		target = l.bind
	default:
		return linted{}, ""
	}
	if err := yaml.UnmarshalStrict(doc, target); err != nil {
		return linted{}, fmt.Sprintf("%s: %s/%s: %s: %s", path, probe.Kind, probe.Metadata.Name, CodeInvalid,
			strings.TrimSpace(err.Error()))
	}
	return l, ""
}

func lines(file, obj string, problems []Problem) []string {
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, fmt.Sprintf("%s: %s: %s: %s: %s", file, obj, p.Code, p.Field, p.Message))
	}
	return out
}
