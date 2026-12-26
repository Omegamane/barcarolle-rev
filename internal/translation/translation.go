// Package translation reads the text files of a translation. They hold no original text: a line names the text it
// replaces by its place and a hash, so a line whose original changed (or was never this one) is left out rather
// than shown in the wrong place.
//
//	speakers.tsv        hash, text            the names over the message box
//	story/<id>.tsv      key, hash, text       an adventure script; key: "synopsis", a message's command index,
//	                                          or <index>.1 and .2 for the answers of a choice
//	master/<Table>.tsv  field, hash, text     a master table's column
//	ui/<bundle>.tsv     path id, hash, text   a screen's fixed texts; "/" in the bundle's name is "+"
//
// Columns are separated by a tab, \n in a text is a line break, lines starting with # are notes. A line that was
// just written may lack its hash; `translate stamp` adds it.
package translation

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Hash names an original text in the translation files.
func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:5])
}

const hashLen = 10

func isHash(s string) bool {
	if len(s) != hashLen {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Line is one translated text. Hash is empty until stamped. Note is a # line, kept as it is.
type Line struct {
	Key, Hash, Text string
	Note            string
}

// Read reads one file.
func Read(path string) ([]Line, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f, path)
}

// Parse reads a file's content; name is for its errors.
func Parse(r io.Reader, name string) ([]Line, error) {
	var out []Line
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		l := strings.TrimSuffix(sc.Text(), "\r")
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") {
			out = append(out, Line{Note: l})
			continue
		}
		c := strings.Split(l, "\t")
		switch {
		case len(c) == 2:
			out = append(out, Line{Key: c[0], Text: unescape(c[1])})
		case len(c) == 3 && (c[1] == "" || isHash(c[1])):
			out = append(out, Line{Key: c[0], Hash: c[1], Text: unescape(c[2])})
		default:
			return nil, fmt.Errorf("%s:%d: want key, hash and text with tabs between them", name, n)
		}
	}
	return out, sc.Err()
}

// Write replaces a file.
func Write(path string, lines []Line) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, Format(lines), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Format is a file's content.
func Format(lines []Line) []byte {
	var b bytes.Buffer
	for _, l := range lines {
		if l.Key == "" {
			b.WriteString(l.Note + "\n")
			continue
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\n", l.Key, l.Hash, escape(l.Text))
	}
	return b.Bytes()
}

func escape(s string) string   { return strings.ReplaceAll(s, "\n", `\n`) }
func unescape(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }

// Texts is a whole translation, by hash of the original.
type Texts struct {
	Speakers map[string]string
	Story    map[int]map[string]Line // adventure id, key
	Master   Master
	UI       map[string]map[int64]Line // bundle, path id
	Unhashed int                       // lines left out: not stamped yet
}

// Master is table, field, hash of the original, text.
type Master map[string]map[string]map[string]string

// Load reads a translation's folder.
func Load(dir string) (*Texts, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	t := New()
	return t, Files(dir, func(kind, name, path string) error {
		lines, err := Read(path)
		if err != nil {
			return err
		}
		return t.Add(kind, name, path, lines)
	})
}

// LoadFS reads a translation from a file system, for the drafts inside the program.
func LoadFS(fsys fs.FS) (*Texts, error) {
	t := New()
	return t, FilesFS(fsys, func(kind, name, path string) error {
		f, err := fsys.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		lines, err := Parse(f, path)
		if err != nil {
			return err
		}
		return t.Add(kind, name, path, lines)
	})
}

// New is an empty translation.
func New() *Texts {
	return &Texts{Speakers: map[string]string{}, Story: map[int]map[string]Line{}, Master: Master{},
		UI: map[string]map[int64]Line{}}
}

// Add puts a file's lines into the translation, over what is there. kind and name are Files's; path is for errors.
func (t *Texts) Add(kind, name, path string, lines []Line) error {
	for _, l := range lines {
		if l.Key == "" || l.Text == "" {
			continue
		}
		if l.Hash == "" && kind != "speakers" {
			t.Unhashed++
			continue
		}
		switch kind {
		case "speakers":
			if !isHash(l.Key) {
				return fmt.Errorf("%s: %q isn't a hash", path, l.Key)
			}
			t.Speakers[l.Key] = l.Text
		case "story":
			id, err := strconv.Atoi(name)
			if err != nil {
				return fmt.Errorf("%s: not an adventure id", path)
			}
			if t.Story[id] == nil {
				t.Story[id] = map[string]Line{}
			}
			t.Story[id][l.Key] = l
		case "master":
			if t.Master[name] == nil {
				t.Master[name] = map[string]map[string]string{}
			}
			if t.Master[name][l.Key] == nil {
				t.Master[name][l.Key] = map[string]string{}
			}
			t.Master[name][l.Key][l.Hash] = l.Text
		case "ui":
			id, err := strconv.ParseInt(l.Key, 10, 64)
			if err != nil {
				return fmt.Errorf("%s: %q isn't a path id", path, l.Key)
			}
			if t.UI[name] == nil {
				t.UI[name] = map[int64]Line{}
			}
			t.UI[name][id] = l
		}
	}
	return nil
}

// Files calls f for every text file: its kind (speakers, story, master, ui) and its name (adventure id, table,
// bundle).
func Files(dir string, f func(kind, name, path string) error) error {
	return FilesFS(os.DirFS(dir), func(kind, name, p string) error {
		return f(kind, name, filepath.Join(dir, filepath.FromSlash(p)))
	})
}

// FilesFS is Files for a file system.
func FilesFS(fsys fs.FS, f func(kind, name, path string) error) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(p) != ".tsv" {
			return err
		}
		kind, name, ok := strings.Cut(strings.TrimSuffix(p, ".tsv"), "/")
		switch {
		case !ok && kind == "speakers":
		case ok && (kind == "story" || kind == "master"):
		case ok && kind == "ui":
			name = strings.ReplaceAll(name, "+", "/") + ".assetbundle"
		default:
			return nil // not a translation file
		}
		return f(kind, name, p)
	})
}
