package compose

import (
	"fmt"
	"maps"
	"slices"

	"go.yaml.in/yaml/v3"
)

// ServiceNames are the names under services of a file, without reading anything else of
// it: which services of a preview its file lists (plan 0045).
func ServiceNames(data []byte) ([]string, error) {
	if len(data) > MaxFile {
		return nil, fmt.Errorf("the Compose file is over %d KiB", MaxFile>>10)
	}
	var doc struct {
		Services map[string]yaml.Node `yaml:"services"` // a Node follows no alias
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the Compose file is not valid YAML: %s", clip(yamlErr(err), 160))
	}
	return slices.Sorted(maps.Keys(doc.Services)), nil
}
