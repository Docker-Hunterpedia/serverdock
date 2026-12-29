package release

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// The news file (plan 0054 D10): a few lines of "what is new" for the update dialog, signed with the
// release keys like a manifest. It is a file of its own because older installs refuse an unknown line
// in the manifest. Its first line differs from both manifests', so no parser accepts another's file.
// Nothing needs it: a release without it, or with a bad one, updates as before.
const (
	// NewsHeaderLine is the first line of a news file.
	NewsHeaderLine = "serverdock-release-news 1"

	// NewsName and NewsSigName are the release asset names.
	NewsName    = "serverdock-news.txt"
	NewsSigName = "serverdock-news.txt.sig"

	MaxNewsSize  = 4 << 10
	MaxNewsLines = 6
	MaxNewsLine  = 200
)

// MarshalNews writes the canonical text: the header, the version, then one line each.
func MarshalNews(version string, lines []string) ([]byte, error) {
	b := []byte(NewsHeaderLine + "\n" + version + "\n" + strings.Join(lines, "\n") + "\n")
	if _, _, err := ParseNews(b); err != nil {
		return nil, err
	}
	return b, nil
}

// ParseNews reads a news file. Every line is printable ASCII: no control, direction or other
// characters that could make the text read as something else.
func ParseNews(b []byte) (version string, lines []string, err error) {
	if len(b) > MaxNewsSize {
		return "", nil, fmt.Errorf("release: the news file is larger than %d bytes", MaxNewsSize)
	}
	s, ok := strings.CutSuffix(string(b), "\n")
	if !ok {
		return "", nil, errors.New("release: the news file does not end with a line feed")
	}
	all := strings.Split(s, "\n")
	if len(all) < 3 || all[0] != NewsHeaderLine {
		return "", nil, errors.New("release: not a news file")
	}
	if _, err := ParseSemVer(all[1]); err != nil {
		return "", nil, fmt.Errorf("release: the news file's version: %w", err)
	}
	lines = all[2:]
	if len(lines) > MaxNewsLines {
		return "", nil, fmt.Errorf("release: the news file has more than %d lines of news", MaxNewsLines)
	}
	for _, l := range lines {
		if len(l) > MaxNewsLine {
			return "", nil, fmt.Errorf("release: a news line is longer than %d characters", MaxNewsLine)
		}
		if strings.TrimSpace(l) == "" {
			return "", nil, errors.New("release: an empty news line")
		}
		for i := 0; i < len(l); i++ {
			if l[i] < 0x20 || l[i] > 0x7e {
				return "", nil, errors.New("release: a news line holds a character that is not printable ASCII")
			}
		}
	}
	return all[1], lines, nil
}

// CheckNews is Verify followed by ParseNews: the file is read only after its signature is good.
// keyID is the key that signed it, for a caller that keeps a list of retired keys.
func CheckNews(news, sig []byte, keys *KeySet) (version string, lines []string, keyID string, err error) {
	id, err := Verify(news, sig, keys)
	if err != nil {
		return "", nil, "", err
	}
	version, lines, err = ParseNews(news)
	return version, lines, id, err
}

const newsMarker = "**What you get.**"

var (
	mdLink      = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`) })
	sentenceEnd = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`[.!?] +`) })
	plain       = sync.OnceValue(func() *strings.Replacer {
		return strings.NewReplacer("`", "", "**", "", "›", ">", "‘", "'", "’", "'", "“", `"`, "”", `"`, "–", "-", "—", "-", "…", "...")
	})
)

// NewsFromChangelog makes the news file of a release from the "What you get." part of its
// changelog section: the list under that line, or else the sentences of that paragraph. It returns
// nil and no error when the section has no such part (a release candidate), and an error when it has
// one that does not fit, so that the maintainer shortens it instead of shipping half of it.
func NewsFromChangelog(changelog []byte, version string) ([]byte, error) {
	section, err := ChangelogSection(changelog, version)
	if err != nil {
		return nil, err
	}
	_, rest, found := strings.Cut("\n"+string(section), "\n"+newsMarker)
	if !found {
		return nil, nil
	}
	para, after, _ := bytes.Cut([]byte(rest), []byte("\n\n"))
	var items []string
	list := strings.TrimSpace(string(para))
	if list == "" || strings.HasPrefix(list, "- ") {
		if list == "" {
			p, _, _ := bytes.Cut(after, []byte("\n\n"))
			list = strings.TrimSpace(string(p))
		}
		for _, l := range strings.Split(list, "\n") {
			item, ok := strings.CutPrefix(l, "- ")
			if !ok {
				return nil, errors.New("changelog: the list under \"What you get.\" holds a line that does not start with \"- \"")
			}
			items = append(items, item)
		}
	} else {
		text := strings.Join(strings.Fields(list), " ")
		for {
			loc := sentenceEnd().FindStringIndex(text)
			if loc == nil {
				break
			}
			items, text = append(items, text[:loc[0]+1]), text[loc[1]:]
		}
		items = append(items, text)
	}
	for i := range items {
		items[i] = strings.TrimSpace(plain().Replace(mdLink().ReplaceAllString(items[i], "$1")))
	}
	b, err := MarshalNews(version, items)
	if err != nil {
		return nil, fmt.Errorf("changelog: \"What you get.\" of %s does not fit the update dialog (at most %d lines of %d plain characters): %w", version, MaxNewsLines, MaxNewsLine, err)
	}
	return b, nil
}
