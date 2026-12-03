package httpapi

import (
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed runner_install.ps1
var windowsInstallPS1 string

// serveBindCLIPS1 serves a PowerShell one-line installer for native Windows machines.
// Handles PowerShell 5.1 TLS 1.2, UTF-8 Chinese output, ExecutionPolicy bypass,
// locked-exe replacement, PATH update, and Windows Scheduled Task background startup.
func serveBindCLIPS1(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.String(http.StatusOK, windowsInstallPS1)
}
