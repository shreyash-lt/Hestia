// Package prompts holds every AI prompt template as a markdown file, embedded
// into the binary. Keeping prompts as files (not string literals) means they
// can be read, diffed and tuned without hunting through Go code.
package prompts

import "embed"

//go:embed *.md
var FS embed.FS
