package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"golang.org/x/sync/errgroup"
)

// The base the gateway and operator images are assembled on, as core's own Dockerfiles use.
const distroless = "gcr.io/distroless/static:nonroot"

var amd64 = v1.Platform{OS: "linux", Architecture: "amd64"}

// keychain hands the push credential to the build's registry and the read credential to core's images, each by
// repository prefix, since both often sit on one host.
type keychain struct{ c Config }

func (k keychain) Resolve(r authn.Resource) (authn.Authenticator, error) {
	for _, cred := range []struct{ prefix, user, token string }{
		{k.c.Registry, "POSEIDON_BUILD_PUSH_USER", "POSEIDON_BUILD_PUSH_TOKEN"},
		{k.c.CoreImages, "POSEIDON_BUILD_PULL_USER", "POSEIDON_BUILD_PULL_TOKEN"},
	} {
		if tok := os.Getenv(cred.token); tok != "" && strings.HasPrefix(r.String(), strings.TrimSuffix(cred.prefix, "-")) {
			return authn.FromConfig(authn.AuthConfig{Username: os.Getenv(cred.user), Password: tok}), nil
		}
	}
	return authn.Anonymous, nil
}

// target is one image Publish pushes: built from out/ or copied from core. A target with an input tag reuses the
// image an earlier build pushed for the same inputs, so an unchanged module keeps its digest across builds.
type target struct {
	name     string // the image name under the registry and every mirror
	inputRef string
	build    func() (remote.Taggable, error)
}

// reservedGatewayFiles are what the gateway image already holds at its root.
var reservedGatewayFiles = []string{"poseidon-gateway", "packs"}

// checkBins refuses a gateway binary of a module poseidon.yaml does not select, a name that is not plain, and one
// that would land on another file of the image: the list comes from build's untrusted output.
func (im Images) checkBins(c Config) error {
	selected := map[string]bool{}
	for _, s := range c.Sources {
		for _, id := range s.Modules {
			selected[id] = true
		}
	}
	seen := map[string]bool{}
	for _, b := range im.GatewayBins {
		f := b.file()
		switch {
		case !selected[b.Module]:
			return fmt.Errorf("images.json names gateway binary %s of module %s, which poseidon.yaml does not select",
				b.Name, b.Module)
		case !plainName.MatchString(b.Name) || !moduleID.MatchString(b.Module):
			return fmt.Errorf("images.json names gateway binary %q of %q", b.Name, b.Module)
		case slices.Contains(reservedGatewayFiles, f) || seen[f]:
			return fmt.Errorf("gateway binary /%s collides with another file of the gateway image", f)
		}
		seen[f] = true
	}
	return nil
}

// publishAll pushes what build made under the build's tag, skipping a tag that already exists, then copies every
// image to each mirror by digest. A tag is never overwritten: an image is pushed only when the registry answers
// 404 for its tag. Names come from poseidon.yaml and module ids alone, whatever build wrote. The gateway goes
// last, so a release whose gateway image exists has all its images. It returns every image it reconciled.
func publishAll(w workdir, c Config) ([]string, error) {
	raw, err := os.ReadFile(w.out("images.json"))
	if err != nil {
		return nil, fmt.Errorf("%w (run poseidon-build build first)", err)
	}
	var im Images
	if err := json.Unmarshal(raw, &im); err != nil {
		return nil, fmt.Errorf("images.json: %w", err)
	}
	if err := errors.Join(im.checkIDs(), im.checkBins(c)); err != nil {
		return nil, err
	}
	if c.Tag != tagRelease && releaseTag != "" {
		return nil, errors.New("-tag names a release, but poseidon.yaml has tag: hash, which names its own")
	}
	t := c.tag()
	if t == "" {
		return nil, errors.New("a release-mode build publishes only with -tag")
	}
	if c.Tag == tagRelease {
		if err := checkTagOnHead(c, t); err != nil {
			return nil, err
		}
	}
	opts := []remote.Option{remote.WithAuthFromKeychain(authn.NewMultiKeychain(keychain{c}, authn.DefaultKeychain)),
		remote.WithPlatform(amd64)}
	var targets []target
	for _, id := range im.CoreModules {
		src := c.coreImage(imageModule + id)
		targets = append(targets, target{name: imageModule + id, build: func() (remote.Taggable, error) {
			return pull(src, opts)
		}})
	}
	for _, id := range im.BuiltModules {
		dir := w.out("modules", id)
		in, ok, err := moduleInputs(w, c, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("images.json names module %s, which poseidon.yaml does not select", id)
		}
		targets = append(targets, target{name: imageModule + id, inputRef: c.image(imageModule+id) + ":" + in,
			build: func() (remote.Taggable, error) {
				p, err := layout.FromPath(dir)
				if err != nil {
					return nil, fmt.Errorf("module %s was not built: %w", id, err)
				}
				return p.ImageIndex()
			}})
	}
	targets = append(targets, target{name: imagePlatform, build: func() (remote.Taggable, error) {
		return platform(w, c, im, opts)
	}})
	switch {
	case im.Operator:
		targets = append(targets, target{name: imageOperator, build: func() (remote.Taggable, error) {
			return assemble(opts, distroless, []string{"/manager"}, map[string]string{"manager": w.out("bin", "manager")})
		}})
	case c.Tag == tagRelease:
		// A release names every image by its tag alone, so core's stock operator is copied under it.
		src := c.coreImage(imageOperator)
		targets = append(targets, target{name: imageOperator, build: func() (remote.Taggable, error) {
			return pull(src, opts)
		}})
	}
	targets = append(targets, target{name: imageGateway, build: func() (remote.Taggable, error) {
		files := map[string]string{"poseidon-gateway": w.out("bin", "poseidon-gateway"), "packs": w.out("packs")}
		for _, b := range im.GatewayBins {
			files[b.file()] = w.out("bin", "gateway", b.file())
		}
		return assemble(opts, distroless, []string{"/poseidon-gateway"}, files)
	}})
	return reconcileAll(c, t, targets, opts)
}

// maxPublishes bounds how many images are pushed and mirrored at once.
const maxPublishes = 8

// reconcileAll publishes targets under tag t side by side and, once every one is in place, the last of them.
func reconcileAll(c Config, t string, targets []target, opts []remote.Option) ([]string, error) {
	seen := map[string]bool{}
	for _, tg := range targets {
		if seen[tg.name] {
			return nil, fmt.Errorf("two images are named %s", tg.name)
		}
		seen[tg.name] = true
	}
	refs := make([]string, len(targets))
	last := len(targets) - 1
	var g errgroup.Group
	g.SetLimit(maxPublishes)
	for i, tg := range targets[:last] {
		g.Go(func() (err error) {
			refs[i], err = reconcile(c, t, tg, opts)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	var err error
	refs[last], err = reconcile(c, t, targets[last], opts)
	return refs, err
}

// reconcile makes tg exist under tag t in the registry and, by digest, in every mirror.
func reconcile(c Config, t string, tg target, opts []remote.Option) (string, error) {
	ref, err := name.NewTag(c.image(tg.name) + ":" + t)
	if err != nil {
		return "", err
	}
	if err := ensure(ref, tg, opts); err != nil {
		return "", err
	}
	for _, m := range c.Mirrors {
		if err := mirror(ref, imageName(m, tg.name)+":"+t, opts); err != nil {
			return "", err
		}
	}
	return ref.String(), nil
}

// exists answers whether ref is in its registry: only a 404 means no, and any other failure stops the publish,
// so a registry hiccup never turns into an overwritten tag.
func exists(ref name.Reference, opts []remote.Option) (*v1.Descriptor, error) {
	desc, err := remote.Head(ref, opts...)
	if err == nil {
		return desc, nil
	}
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	return nil, fmt.Errorf("look up %s: %w", ref, err)
}

// ensure pushes tg under ref unless ref already exists, reusing its input-tagged image when one was pushed before.
func ensure(ref name.Tag, tg target, opts []remote.Option) error {
	if have, err := exists(ref, opts); err != nil || have != nil {
		if err == nil {
			fmt.Fprintf(os.Stderr, "%s exists; kept as it is\n", ref)
		}
		return err
	}
	build, refs, how := tg.build, []name.Tag{ref}, "pushed"
	if tg.inputRef != "" {
		in, err := name.NewTag(tg.inputRef)
		if err != nil {
			return err
		}
		have, err := exists(in, opts)
		switch {
		case err != nil:
			return err
		case have != nil:
			build, how = func() (remote.Taggable, error) { return pull(tg.inputRef, opts) }, "reused "+tg.inputRef+" as"
		default:
			// The input tag first: a rerun after a failure between the two still finds the release tag missing.
			refs = []name.Tag{in, ref}
		}
	}
	img, err := build()
	if err != nil {
		return fmt.Errorf("%s: %w", ref, err)
	}
	for _, r := range refs {
		if err := push(r, img, opts); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "%s %s\n", how, ref)
	return nil
}

// mirror copies primary to dst when dst is missing, and fails when dst holds another digest.
func mirror(primary name.Tag, dst string, opts []remote.Option) error {
	to, err := name.NewTag(dst)
	if err != nil {
		return err
	}
	want, err := remote.Head(primary, opts...)
	if err != nil {
		return err
	}
	have, err := exists(to, opts)
	switch {
	case err != nil:
		return err
	case have != nil && have.Digest != want.Digest:
		return fmt.Errorf("mirror %s holds %s, not %s's %s", to, have.Digest, primary, want.Digest)
	case have != nil:
		return nil
	}
	img, err := pull(primary.String(), opts)
	if err != nil {
		return err
	}
	if err := push(to, img, opts); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "mirrored %s to %s\n", primary, to)
	return nil
}

// checkTagOnHead refuses a release tag that does not name the checked-out commit: the build is that commit.
func checkTagOnHead(c Config, tag string) error {
	out, err := runGit(c.root, "", "tag", "--points-at", "HEAD")
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(out), tag) {
		return fmt.Errorf("-tag %s is not a git tag on HEAD", tag)
	}
	return nil
}

func push(ref name.Tag, img remote.Taggable, opts []remote.Option) error {
	var err error
	switch v := img.(type) {
	case v1.ImageIndex:
		err = remote.WriteIndex(ref, v, opts...)
	case v1.Image:
		err = remote.Write(ref, v, opts...)
	}
	if err != nil {
		return fmt.Errorf("push %s: %w", ref, err)
	}
	return nil
}

// moduleInputs is the input tag of a selected module's vessel image: everything its build reads, by commit. A local
// module builds from its two trees as committed, plus the Go binaries the build handed its Dockerfile.
func moduleInputs(w workdir, c Config, id string) (string, bool, error) {
	for _, s := range c.Sources {
		if !slices.Contains(s.Modules, id) {
			continue
		}
		inputs := []any{id, s.Git, s.Commit, s.Path, c.Core, tagFormat}
		if s.Local != "" {
			var trees []string
			for _, p := range []string{filepath.Join("modules", id), filepath.Join("packs", "modules", id)} {
				h, err := treeHash(s.dir, p)
				if err != nil {
					return "", false, err
				}
				trees = append(trees, h)
			}
			bins, err := hashTree(w.out("go-context", id))
			if err != nil {
				return "", false, err
			}
			inputs = []any{id, trees, bins, c.Core, tagFormat}
		}
		norm, _ := json.Marshal(inputs)
		sum := sha256.Sum256(norm)
		return "in-" + hex.EncodeToString(sum[:])[:12], true, nil
	}
	return "", false, nil
}

// hashTree is the sha256 of every regular file under dir, by path; empty when dir does not exist.
func hashTree(dir string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == dir {
			return filepath.SkipDir
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out, err
}

func pull(ref string, opts []remote.Option) (remote.Taggable, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, err
	}
	desc, err := remote.Get(r, opts...)
	if err != nil {
		return nil, err
	}
	if desc.MediaType.IsIndex() {
		return desc.ImageIndex()
	}
	return desc.Image()
}

// assemble is base plus one layer holding files (image path → local file or directory), run as entrypoint.
func assemble(opts []remote.Option, base string, entrypoint []string, files map[string]string) (
	remote.Taggable, error,
) {
	ref, err := name.ParseReference(base)
	if err != nil {
		return nil, err
	}
	img, err := remote.Image(ref, opts...)
	if err != nil {
		return nil, err
	}
	layer, err := layerOf(files)
	if err != nil {
		return nil, err
	}
	if img, err = mutate.AppendLayers(img, layer); err != nil {
		return nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, err
	}
	cfg = cfg.DeepCopy()
	cfg.Config.Entrypoint, cfg.Config.Cmd = entrypoint, nil
	cfg.Config.User, cfg.Config.WorkingDir = "65532:65532", "/"
	return mutate.ConfigFile(img, cfg)
}

// platform is core's platform image, plus one layer of the packs of selected modules that ship no vessel image.
func platform(w workdir, c Config, im Images, opts []remote.Option) (remote.Taggable, error) {
	ref, err := name.ParseReference(c.coreImage(imagePlatform))
	if err != nil {
		return nil, err
	}
	img, err := remote.Image(ref, opts...)
	if err != nil {
		return nil, err
	}
	if len(im.PlatformPacks) == 0 {
		return img, nil
	}
	files := map[string]string{}
	for _, id := range im.PlatformPacks {
		files["share/packs/modules/"+id] = w.out("platform-packs", id)
	}
	if err := refuseShadowing(img, files); err != nil {
		return nil, err
	}
	layer, err := layerOf(files)
	if err != nil {
		return nil, err
	}
	return mutate.AppendLayers(img, layer)
}

// refuseShadowing fails when a path the layer adds already exists in img: a module pack must not replace core's.
func refuseShadowing(img v1.Image, files map[string]string) error {
	rc := mutate.Extract(img)
	defer rc.Close()
	tr := tar.NewReader(rc)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p := path.Clean(strings.TrimPrefix(h.Name, "./"))
		for dst := range files {
			if p == dst || strings.HasPrefix(p, dst+"/") {
				return fmt.Errorf("the platform already ships %s", dst)
			}
		}
	}
}

// layerOf is one root-owned layer holding each local file or directory at its image path.
func layerOf(files map[string]string) (v1.Layer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	seen := map[string]bool{}
	writeDirs := func(p string) error {
		var parents []string
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			parents = append([]string{d}, parents...)
		}
		for _, d := range parents {
			if seen[d] {
				continue
			}
			seen[d] = true
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d + "/", Mode: 0o755}); err != nil {
				return err
			}
		}
		return nil
	}
	for _, dst := range sortedKeys(files) {
		src := files[dst]
		err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			name := path.Join(dst, filepath.ToSlash(rel))
			info, err := d.Info()
			if err != nil {
				return err
			}
			if err := writeDirs(name); err != nil {
				return err
			}
			if d.IsDir() {
				if seen[name] {
					return nil
				}
				seen[name] = true
				return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755})
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%s: only regular files go into an image", p)
			}
			mode := int64(0o644)
			if info.Mode()&0o111 != 0 {
				mode = 0o755
			}
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: mode, Size: info.Size()}); err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			_, err = io.Copy(tw, f)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	return tarball.LayerFromOpener(func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// buildPacksImage is the vessel image of a module whose vessel part is only its packs/modules/<id>: module.json
// and packs/, linted like any module image, written as an OCI layout for publish.
func buildPacksImage(w workdir, initBin, packs, id string) error {
	tree, err := w.freshScratchTree(id)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tree) }()
	if err := copyTree(packs, filepath.Join(tree, "packs"), false); err != nil {
		return err
	}
	manifest := fmt.Sprintf(`{"apiVersion": 1, "id": %q, "packs": "packs"}`+"\n", id)
	if err := os.WriteFile(filepath.Join(tree, "module.json"), []byte(manifest), 0o644); err != nil {
		return err
	}
	if err := run(tree, initBin, "lint-module", tree); err != nil {
		return err
	}
	layer, err := layerOf(map[string]string{
		"module.json": filepath.Join(tree, "module.json"), "packs": filepath.Join(tree, "packs"),
	})
	if err != nil {
		return err
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		return err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return err
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture = amd64.OS, amd64.Architecture
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		return err
	}
	lp, err := layout.Write(w.out("modules", id), empty.Index)
	if err != nil {
		return err
	}
	return lp.AppendImage(img, layout.WithPlatform(amd64))
}

// extractLayout writes the filesystem of the linux/amd64 image in an OCI layout into dir, for lint to read.
func extractLayout(layoutDir, dir string) error {
	lp, err := layout.FromPath(layoutDir)
	if err != nil {
		return err
	}
	idx, err := lp.ImageIndex()
	if err != nil {
		return err
	}
	man, err := idx.IndexManifest()
	if err != nil {
		return err
	}
	var img v1.Image
	for _, d := range man.Manifests {
		if d.MediaType.IsImage() && (d.Platform == nil || d.Platform.Satisfies(amd64)) {
			if img, err = idx.Image(d.Digest); err != nil {
				return err
			}
			break
		}
	}
	if img == nil {
		return fmt.Errorf("%s holds no linux/amd64 image", layoutDir)
	}
	rc := mutate.Extract(img)
	defer func() { _ = rc.Close() }()
	return untar(tar.NewReader(rc), dir)
}

// untar writes an image filesystem under dir, refusing any entry that would land outside it.
func untar(tr *tar.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		entry := path.Clean("/" + h.Name)
		if entry == "/" {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(entry))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(dst, 0o755)
		case tar.TypeReg:
			err = writeFile(dst, tr, os.FileMode(h.Mode)&0o755|0o644)
		case tar.TypeSymlink:
			if err = os.MkdirAll(filepath.Dir(dst), 0o755); err == nil {
				err = os.Symlink(h.Linkname, dst)
			}
		default:
			err = fmt.Errorf("%s: a %c entry has no place in a module image", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

func writeFile(dst string, r io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
