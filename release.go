package main

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const releaseCSVPath = "containers/gitops-operator-bundle/bundle/manifests/gitops-operator.clusterserviceversion.yaml"

var (
	releaseImageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	releaseObjectID    = regexp.MustCompile(`^([a-fA-F0-9]{40}|[a-fA-F0-9]{64})$`)
	releaseBuildID     = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[0-9]+$`)
)

// loadRelease enriches a build with source metadata from its pinned release
// commit. The worktree (if any) is neither read nor changed.
func loadRelease(repo string, build *Build) error {
	if build == nil || !releaseBuildID.MatchString(build.ID) {
		return fmt.Errorf("expected build ID in x.y.z-n form")
	}
	if repo == "" || !releaseObjectID.MatchString(build.Revision) {
		return fmt.Errorf("build %s: expected a local repository and full commit SHA", build.ID)
	}
	catFile := func(mode, object string) ([]byte, error) {
		cmd := exec.Command("git", "--no-replace-objects", "-C", repo, "cat-file", mode, object)
		// Never fetch missing objects, even in a partial clone. Do not let
		// an inherited GIT_DIR redirect the read to a different repository.
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}
		return cmd.Output()
	}
	typ, err := catFile("-t", build.Revision)
	if err != nil || strings.TrimSpace(string(typ)) != "commit" {
		return fmt.Errorf("build %s: revision is not an available local commit", build.ID)
	}
	readBlob := func(name string) ([]byte, error) {
		data, err := catFile("blob", build.Revision+":"+name)
		if err != nil {
			return nil, fmt.Errorf("build %s: cannot read %s at %s: %w", build.ID, name, build.Revision, err)
		}
		return data, nil
	}
	id, err := readBlob("BUILD")
	if err != nil {
		return err
	}
	if strings.TrimPrefix(strings.TrimSpace(string(id)), "v") != build.ID {
		return fmt.Errorf("build %s: BUILD at %s does not match", build.ID, build.Revision)
	}
	data, err := readBlob("config.yaml")
	if err != nil {
		return err
	}
	var config struct {
		Sources []struct {
			Path   string `yaml:"path"`
			URL    string `yaml:"url"`
			Ref    string `yaml:"ref"`
			Commit string `yaml:"commit"`
		} `yaml:"sources"`
		KonfluxImages  []releaseImageConfig `yaml:"konfluxImages"`
		ExternalImages []releaseImageConfig `yaml:"externalImages"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("build %s: invalid config.yaml: %w", build.ID, err)
	}
	components := maps.Clone(build.Components)
	if components == nil {
		components = make(map[string]Component)
	}
	seen := make(map[string]bool, len(config.Sources))
	for _, src := range config.Sources {
		if src.Path == "." || !fs.ValidPath(src.Path) {
			return fmt.Errorf("build %s: invalid source path in config.yaml", build.ID)
		}
		name := path.Base(src.Path)
		if seen[name] {
			return fmt.Errorf("build %s: duplicate source basename %q", build.ID, name)
		}
		seen[name] = true
		c := components[name]
		if c.Ref == "" {
			c.Ref = src.Ref // branch and tag names are not resolved versions
		}
		if c.SourceURL == "" {
			c.SourceURL = src.URL
		}
		if c.Commit == "" {
			c.Commit = src.Commit
		}
		components[name] = c
	}
	if build.ReadCSV {
		data, err := readBlob(releaseCSVPath)
		if err != nil {
			return err
		}
		if err := mergeReleaseImages(data, config.KonfluxImages, config.ExternalImages, seen, components); err != nil {
			return fmt.Errorf("build %s: relatedImages: %w", build.ID, err)
		}
	}
	build.Components = components
	return nil
}

type releaseImageConfig struct {
	Name       string `yaml:"name"`
	BuildRef   string `yaml:"buildRef"`
	ReleaseRef string `yaml:"releaseRef"`
	Image      string `yaml:"image"`
}

type releaseRelatedImage struct {
	Name  string `yaml:"name"`
	Image string `yaml:"image"`
}

// Strip a tag for repository comparison, without stripping a registry port.
func releaseImageRepo(ref string) string {
	repo, _, _ := strings.Cut(ref, "@")
	if colon := strings.LastIndexByte(repo, ':'); colon > strings.LastIndexByte(repo, '/') {
		repo = repo[:colon]
	}
	return repo
}

func mergeReleaseImages(data []byte, konflux, external []releaseImageConfig, sourceNames map[string]bool, components map[string]Component) error {
	var csv struct {
		Spec struct {
			RelatedImages []releaseRelatedImage `yaml:"relatedImages"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(data, &csv); err != nil {
		return err
	}

	// Link repositories by exact config entries, never by basename or by
	// guessing that e.g. an argocd image is built from the argo-cd source.
	targetByRepo := map[string]string{}
	index := func(ref, target string) {
		repo := releaseImageRepo(ref)
		if repo == "" {
			return
		}
		if old, ok := targetByRepo[repo]; ok && old != target {
			target = "" // conflicting owners: keep CSV entries separate
		}
		targetByRepo[repo] = target
	}
	for _, cfg := range konflux {
		if !validReleaseImageName(cfg.Name) {
			return fmt.Errorf("invalid konflux image name %q", cfg.Name)
		}
		target := "image/" + cfg.Name
		if sourceNames[cfg.Name] {
			target = cfg.Name
		}
		index(cfg.BuildRef, target)
		index(cfg.ReleaseRef, target)
	}
	for _, cfg := range external {
		if !validReleaseImageName(cfg.Name) {
			return fmt.Errorf("invalid external image name %q", cfg.Name)
		}
		// An external image is not built from a same-named local source.
		index(cfg.Image, "image/"+cfg.Name)
	}

	// Decide all associations before writing. Two different pins for one
	// prospective component must not let whichever row came first win.
	type pin struct{ target, fallback, ref string }
	var pins []pin
	first := map[string]string{}
	conflicts := map[string]bool{}
	for _, row := range csv.Spec.RelatedImages {
		ref, digest, pinned := strings.Cut(row.Image, "@")
		if !pinned {
			continue
		} // a mutable tag is not evidence of a digest
		if !releaseImageDigest.MatchString(digest) || releaseImageRepo(ref) == "" || strings.ContainsAny(ref, " \t\r\n") || !validReleaseImageName(row.Name) {
			return fmt.Errorf("invalid pinned related image %q", row.Name)
		}
		fallback := "image/" + row.Name
		target := targetByRepo[releaseImageRepo(ref)]
		if target == "" {
			target = fallback
		}
		if previous := first[target]; previous != "" && previous != row.Image {
			conflicts[target] = true
		}
		if supplied := components[target].Digest; supplied != "" && supplied != row.Image {
			conflicts[target] = true
		}
		first[target] = row.Image
		pins = append(pins, pin{target, fallback, row.Image})
	}
	for _, p := range pins {
		key := p.target
		if conflicts[key] {
			key = p.fallback
		}
		c := components[key]
		if c.Digest != "" && c.Digest != p.ref {
			return fmt.Errorf("conflicting digests for %q", key)
		}
		c.Digest = p.ref
		components[key] = c
	}
	return nil
}

func validReleaseImageName(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.Contains(name, "/")
}
