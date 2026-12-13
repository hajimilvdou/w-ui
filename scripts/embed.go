package scripts

import (
	_ "embed"
	"net/http"
)

//go:generate go run sync_installers.go
//go:embed install-agent.sh
var installAgentScript []byte

// InstallAgentHandler serves the embedded Agent systemd installation script on GET /scripts/install-agent.sh.
func InstallAgentHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(installAgentScript)
	})
}
