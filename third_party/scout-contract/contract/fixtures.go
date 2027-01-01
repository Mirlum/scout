package contract

import "embed"

// FixturesDir is the directory inside the module containing the normative
// fixtures of wire version 1.
const FixturesDir = "testdata/v1"

// FixturesFS embeds the versioned contract fixtures so both the contracttest
// suite and any consumer importing this module read the same bytes.
//
//go:embed testdata/v1/*.json
var FixturesFS embed.FS
