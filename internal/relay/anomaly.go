package relay

import (
	"happy-relay/internal/store"
)

// SetAnomalyHook 注入「渠道异常」回调（api 层用它驱动 Agent 故障自愈）。
// 传 nil 可关闭通知。回调应当是快速、非阻塞的——它运行在转发热路径上，
// 耗时工作由 api 层投递到后台队列处理。
func (e *Engine) SetAnomalyHook(fn func(AnomalyEvent)) {
	e.onAnomaly = fn
}

// notifyAnomaly 在渠道失败后尝试发出异常通知。
// 只在回调已注入时构造事件（无回调时零开销），且回调 panic 不影响转发。
func (e *Engine) notifyAnomaly(p store.Provider, model, upstream string, err error) {
	if e.onAnomaly == nil || err == nil {
		return
	}
	ev := anomalyFromError(p, model, upstream, err)
	if ev == nil {
		return
	}
	defer func() {
		// Agent 通知是旁路，绝不能因为回调异常打断真实请求的故障转移。
		_ = recover()
	}()
	e.onAnomaly(*ev)
}
