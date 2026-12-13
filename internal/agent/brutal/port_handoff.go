package brutal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"syscall"

	"w-ui/pkg/protocol"
)

// --- 只对移交时仍被占用的监听重试一次，不重放其他规则或重置控制器策略 ---
func applyPortBatch(ctx context.Context, desired map[string]protocol.CustomBrutalPort, apply func(string, protocol.CustomBrutalPort) error) error {
	var failed []int
	var causes []error
	for key, cp := range desired {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		err := apply(key, cp)
		if errors.Is(err, syscall.EADDRINUSE) && (ctx == nil || ctx.Err() == nil) {
			err = apply(key, cp)
		}
		if err != nil {
			failed = append(failed, cp.ListenPort)
			causes = append(causes, err)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	// --- 回执限制长度且不含目标地址，错误链保留底层原因供本地判断 ---
	slices.Sort(failed)
	return &portFailures{ports: failed, causes: causes}
}

type portFailures struct {
	ports  []int
	causes []error
}

func (e *portFailures) Error() string {
	const limit = 8
	if len(e.ports) > limit {
		return fmt.Sprintf("自定义 TCP 端口 %v 等共 %d 个启动失败", e.ports[:limit], len(e.ports))
	}
	return fmt.Sprintf("自定义 TCP 端口 %v 启动失败", e.ports)
}

func (e *portFailures) Unwrap() []error { return e.causes }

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
		// --- 关闭监听可能耗时，停机时不再让出下一个端口或重新启动内核 ---
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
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
