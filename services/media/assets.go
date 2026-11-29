// Package media contains the scripts shipped with the Media Stack's Compose plan.
package media

import _ "embed"

//go:embed import-ebook
var ImportEbook string

//go:embed ebook-intake-init
var EbookIntakeInit string

//go:embed ebook-calibredb
var EbookCalibreDB string
