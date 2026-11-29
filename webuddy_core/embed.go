package webuddycore

import "embed"

// FS embeds the Python KB & Code Graph bridge plus built-in domain KBs so
// standalone binaries work without external source trees or WEBUDDY_CORE_DIR.
//
//go:embed bridge.py kb/*.md tmh/*.py
var FS embed.FS
