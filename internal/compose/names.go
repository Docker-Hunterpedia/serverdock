package compose

import (
	"fmt"
	"maps"
	"slices"

	"go.yaml.in/yaml/v3"
)

// boundedRoot is the file as nodes, refused when it is too large to decode: a small file can
// merge one long mapping many times.
func boundedRoot(data []byte) (*yaml.Node, error) {
	if len(data) > MaxFile {
		return nil, fmt.Errorf("the Compose file is over %d KiB", MaxFile>>10)
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("the Compose file is not valid YAML: %s", clip(yamlErr(err), 160))
	}
	if err := bounded(&root); err != nil {
		return nil, fmt.Errorf("the Compose file was refused: %w", err)
	}
	return &root, nil
}

// CheckBounds refuses a file that is too large to be read at all.
func CheckBounds(data []byte) error {
	_, err := boundedRoot(data)
	return err
}

// ServiceNames are the names under services of a file, without reading anything else of
// it: which services of a preview its file lists (plan 0045).
func ServiceNames(data []byte) ([]string, error) {
	root, err := boundedRoot(data)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Services map[string]yaml.Node `yaml:"services"` // a Node follows no alias
	}
	if err := root.Decode(&doc); err != nil {
		return nil, fmt.Errorf("the Compose file is not valid YAML: %s", clip(yamlErr(err), 160))
	}
	return slices.Sorted(maps.Keys(doc.Services)), nil
}
