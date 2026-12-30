// Package drafts holds the English draft the translators' editor starts from (internal/transedit). It was made with
// language models and nobody has checked it: a line leaves the drafts when somebody confirms or rewrites it in the
// editor. Like every translation file it holds no text of the game, only places, hashes and the English.
package drafts

import (
	"embed"
	"io/fs"

	"barcarolle-rev/internal/translation"
)

//go:embed en
var files embed.FS

// English is the draft.
func English() (*translation.Texts, error) {
	sub, err := fs.Sub(files, "en")
	if err != nil {
		return nil, err
	}
	return translation.LoadFS(sub)
}
