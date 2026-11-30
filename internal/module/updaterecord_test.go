package module

import (
	"path/filepath"
	"testing"
)

// 用临时文件构造一个已落盘的 running+migrating 记录，
// 重启（重建 Store）后按注入的 checker 对账：成功改判 / 失败改判。
func TestMigratorReconciliationOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "container-updates.json")

	store := NewUpdateRecordStore(path)
	rec := &ContainerUpdateRecord{
		ID:              "rec-1",
		ContainerName:   "dockercopilot3",
		OriginalID:      "oldid",
		OriginalImage:   "liuloktar/dockercopilot:2.5.1",
		ImageNameAndTag: "liuloktar/dockercopilot:2.5.2",
		RenamedTo:       "dockercopilot3-bak-1",
		WasRunning:      true,
		Phase:           PhaseMigrating,
		Status:          StatusRunning,
	}
	store.Begin(rec)

	checkerCalls := 0
	store.SetMigratorChecker(func(r ContainerUpdateRecord) (bool, string) {
		checkerCalls++
		return false, ""
	})

	// 重建 Store 模拟服务重启，触发 ensureLoadedLocked 对账
	reloaded := NewUpdateRecordStore(path)
	reloaded.SetMigratorChecker(func(r ContainerUpdateRecord) (bool, string) {
		checkerCalls++
		return false, "更新后的容器未在运行"
	})
	got, ok := reloaded.Snapshot("dockercopilot3")
	if !ok {
		t.Fatalf("重启后应保留记录")
	}
	if got.Status != StatusFailed || got.Phase != PhaseFailed {
		t.Fatalf("checker=false 时应改判失败, got %s/%s", got.Status, got.Phase)
	}
	if got.Error == "" {
		t.Fatalf("失败记录应带错误说明")
	}

	// 成功路径：磁盘上记录再次处于 running+migrating（重新写入），checker 返回 true
	reloaded.Update("dockercopilot3", func(r *ContainerUpdateRecord) {
		r.Status = StatusRunning
		r.Phase = PhaseMigrating
		r.Error = ""
	})
	again := NewUpdateRecordStore(path)
	again.SetMigratorChecker(func(r ContainerUpdateRecord) (bool, string) {
		checkerCalls++
		return true, ""
	})
	got, ok = again.Snapshot("dockercopilot3")
	if !ok {
		t.Fatalf("重启后应保留记录")
	}
	if got.Status != StatusSucceeded || got.Phase != PhaseDone {
		t.Fatalf("checker=true 时应改判成功, got %s/%s", got.Status, got.Phase)
	}
	if checkerCalls < 2 {
		t.Fatalf("checker 应被调用至少两次, got %d", checkerCalls)
	}
}

func TestRunningWithoutMigratingStillMarksFailed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "container-updates.json")
	store := NewUpdateRecordStore(path)
	store.Begin(&ContainerUpdateRecord{
		ID:            "rec-2",
		ContainerName: "web",
		Phase:         PhasePulling,
		Status:        StatusRunning,
	})
	// 不注入 checker：普通 running 记录重启后仍应按失败处理
	reloaded := NewUpdateRecordStore(path)
	reloaded.SetMigratorChecker(func(r ContainerUpdateRecord) (bool, string) {
		t.Fatalf("非 migrating 记录不应触发 checker")
		return true, ""
	})
	got, ok := reloaded.Snapshot("web")
	if !ok {
		t.Fatalf("重启后应保留记录")
	}
	if got.Status != StatusFailed || got.Phase != PhaseFailed {
		t.Fatalf("普通 running 记录应改判失败, got %s/%s", got.Status, got.Phase)
	}
}
