package hooks

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/andrew8088/calvin/internal/config"
	"github.com/andrew8088/calvin/internal/logging"
)

type Hook struct {
	Name string
	Type string
	Path string
}

var ValidTypes = []string{"before-event-start", "on-event-start", "on-event-end", "after-sync"}

func IsValidType(hookType string) bool {
	for _, validType := range ValidTypes {
		if hookType == validType {
			return true
		}
	}
	return false
}

func Discover() (map[string][]Hook, error) {
	return DiscoverFrom(config.HooksDir())
}

func DiscoverType(hookType string) ([]Hook, error) {
	return discoverTypeFrom(config.HooksDir(), hookType)
}

func DiscoverFrom(baseDir string) (map[string][]Hook, error) {
	result := make(map[string][]Hook)

	for _, hookType := range ValidTypes {
		hookList, err := discoverTypeFrom(baseDir, hookType)
		if err != nil {
			return nil, err
		}
		if len(hookList) > 0 {
			result[hookType] = hookList
		}
	}

	return result, nil
}

func discoverTypeFrom(baseDir, hookType string) ([]Hook, error) {
	dir := filepath.Join(baseDir, hookType)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var hookList []Hook
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.Mode()&0111 == 0 {
			logging.Get().Warn("hooks", "Skipping non-executable hook: "+path+". Fix: chmod +x "+path)
			continue
		}

		hookList = append(hookList, Hook{Name: entry.Name(), Type: hookType, Path: path})
	}

	sort.Slice(hookList, func(i, j int) bool { return hookList[i].Name < hookList[j].Name })
	return hookList, nil
}

func CountByType() (map[string]int, error) {
	hooks, err := Discover()
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for hookType, list := range hooks {
		counts[hookType] = len(list)
	}
	return counts, nil
}
