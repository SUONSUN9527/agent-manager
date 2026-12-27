// Package plugins holds the plugins that ship with a release, a folder each.
package plugins

import "embed"

//go:embed */plugin.lua
var Bundled embed.FS
