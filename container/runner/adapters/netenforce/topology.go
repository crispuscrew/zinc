package netenforce

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	provision "github.com/crispuscrew/zinc/common/adapters/network"
	"github.com/crispuscrew/zinc/common/domain/schema"
)

// Only an absent implicit manifest selects pasta. Bad or explicitly requested
// provisioning must not turn into a different transport.
func (enforcer Enforcer) expectsManifest(cfg schema.AppConfig) (bool, error) {
	if enforcer.Load != nil || os.Getenv("ZINC_NETWORK_MANIFEST_DIR") != "" {
		return true, nil
	}
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if runtime == "" {
		return false, nil
	}
	path, err := provision.ManifestPath(cfg.AppNameID)
	if err != nil {
		return false, err
	}
	// A dangling provisioning directory is not an absent manifest.
	for _, directory := range []string{runtime, filepath.Join(runtime, "zinc"), filepath.Dir(path)} {
		info, err := os.Lstat(directory)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() {
			return false, fmt.Errorf("unsafe manifest directory %s", directory)
		}
	}
	_, err = os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

var podIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (enforcer Enforcer) ownedPastaPod(app string) (string, error) {
	if enforcer.PastaPod != nil {
		return enforcer.PastaPod(app)
	}
	name := "^" + regexp.QuoteMeta(PodName(app)) + "$"
	value, err := podmanOutput("pod", "ps", "--filter", "name="+name, "--filter", "label="+pastaLabel, "--no-trunc", "--format", "{{.ID}}")
	if err != nil {
		return "", err
	}
	pod := strings.TrimSpace(value)
	if pod != "" && !podIDPattern.MatchString(pod) {
		return "", fmt.Errorf("ambiguous pasta pod for %s", app)
	}
	return pod, nil
}
