//go:build e2e

package main

// Importing the automation plugin opts the app into MYGO_AUTOMATION. It must
// only be linked into test builds: release builds exclude it.
import _ "github.com/egoist/mygo/plugins/automation"
