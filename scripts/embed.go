package scripts

import (
	_ "embed"
	"net/http"
	"strings"
)

//go:generate go run sync_installers.go
//go:embed install-agent.sh
var installAgentScript []byte

//go:embed uninstall.sh
var uninstallScript []byte

// BrutalCleanupShell 供节点与独立卸载程序复用同一份模块清理逻辑。
func BrutalCleanupShell() string {
	_, body, _ := strings.Cut(string(uninstallScript), "# BEGIN WUI_BRUTAL_CLEANUP")
	body, _, _ = strings.Cut(body, "# END WUI_BRUTAL_CLEANUP")
	return body
}

// InstallAgentHandler serves embedded deployment scripts on GET /scripts/install-agent.sh
// and GET /scripts/uninstall.sh.
func InstallAgentHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		if strings.HasSuffix(r.URL.Path, "/uninstall.sh") {
			_, _ = w.Write(uninstallScript)
			return
		}
		_, _ = w.Write(installAgentScript)
	})
}
