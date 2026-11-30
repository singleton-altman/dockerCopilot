package container

import "testing"

// 删除容器的状态保护只应拦截运行/暂停/重启中/删除中的容器。
func TestTransientState(t *testing.T) {
	blocked := []string{"paused", "restarting", "removing"}
	for _, s := range blocked {
		if !transientState(s) {
			t.Fatalf("%q 应被视为不可删除状态", s)
		}
	}
	allowed := []string{"exited", "created", "dead", ""}
	for _, s := range allowed {
		if transientState(s) {
			t.Fatalf("%q 不应被状态保护拦截（running 另有独立判断）", s)
		}
	}
}
