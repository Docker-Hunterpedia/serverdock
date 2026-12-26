package compose

import (
	"errors"
	"fmt"

	"go.yaml.in/yaml/v3"
)

// Limits on what a file may grow into. A small file can name one value thousands of times
// through aliases, so each is counted with its aliases written out.
const (
	maxDepth   = 64
	maxKey     = 512
	maxText    = 1 << 20 // bytes of values, and again of interpolated text
	maxNesting = 8       // ${ within ${
)

// bounded judges the whole node tree before anything of it is read, so it holds for every
// key there is and will be: no alias holds itself, and written out the file has at most
// maxNodes values, maxText bytes of them, maxDepth levels and no key longer than maxKey.
func bounded(doc *yaml.Node) error {
	type size struct{ nodes, text, depth int }
	done := map[*yaml.Node]size{}
	open := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node, above int) (size, error)
	walk = func(n *yaml.Node, above int) (size, error) {
		n = written(n)
		if open[n] {
			return size{}, errors.New("an alias contains itself")
		}
		s, ok := done[n]
		if !ok {
			if above > maxDepth {
				return s, fmt.Errorf("the file nests deeper than %d levels", maxDepth)
			}
			s = size{nodes: 1, text: len(n.Value)}
			open[n] = true
			for i, c := range n.Content {
				if n.Kind == yaml.MappingNode && i%2 == 0 && len(written(c).Value) > maxKey {
					return s, fmt.Errorf("a key is longer than %d bytes", maxKey)
				}
				sub, err := walk(c, above+1)
				if err != nil {
					return s, err
				}
				s.nodes, s.text, s.depth = s.nodes+sub.nodes, s.text+sub.text, max(s.depth, sub.depth+1)
				// Checked at every step, so no sum can grow large.
				if s.nodes > maxNodes {
					return s, errors.New("written out with its aliases, the file has too many values")
				}
				if s.text > maxText {
					return s, errors.New("written out with its aliases, the file holds too much text")
				}
			}
			delete(open, n)
			done[n] = s
		}
		if above+s.depth > maxDepth {
			return s, fmt.Errorf("the file nests deeper than %d levels", maxDepth)
		}
		return s, nil
	}
	_, err := walk(doc, 0)
	return err
}

// written is the node an alias stands for; its own Value is only the anchor's name.
func written(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}
