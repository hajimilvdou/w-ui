package brutal

import (
	"context"
	"errors"
	"fmt"

	"w-ui/pkg/protocol"
)

// --- 只暂存实际运行且必须让位的转发，不恢复此前就未能启动的规则 ---
func withPortHandoff(ctx context.Context, inbounds []protocol.InboundRuntimeSpec,
	active map[string]protocol.CustomBrutalPort, release func(string), restart func() error,
	restore func(map[string]protocol.CustomBrutalPort) error,
) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if len(active) == 0 || len(inbounds) == 0 {
		return restart()
	}
	byPort := make(map[int]string, len(active))
	for key, cp := range active {
		byPort[cp.ListenPort] = key
	}
	var paused map[string]protocol.CustomBrutalPort
	for i := range inbounds {
		inb := &inbounds[i]
		key, used := byPort[inb.ListenPort]
		if !used || !inb.UsesTCPListener() {
			continue
		}
		if paused == nil {
			paused = make(map[string]protocol.CustomBrutalPort)
		}
		paused[key] = active[key]
		delete(byPort, inb.ListenPort)
		release(key)
	}
	err := restart()
	if err == nil || len(paused) == 0 || (ctx != nil && ctx.Err() != nil) {
		return err
	}
	if rollbackErr := restore(paused); rollbackErr != nil {
		return errors.Join(err, fmt.Errorf("恢复原自定义转发失败: %w", rollbackErr))
	}
	return err
}
