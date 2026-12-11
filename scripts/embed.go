package scripts

import _ "embed"

// InstallSH is the POSIX shell one-liner installer served by GET /install.sh
// and also directly runnable from GitHub raw URL.
//
//go:embed install.sh
var InstallSH string

// InstallPS1 is the Windows PowerShell one-liner installer served by GET /install.ps1
// and also directly runnable from GitHub raw URL.
//
//go:embed install.ps1
var InstallPS1 string
