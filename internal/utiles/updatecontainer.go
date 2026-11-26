package utiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	dockerMsgType "github.com/docker/docker/pkg/jsonmessage"
	"github.com/google/uuid"
	"github.com/onlyLTY/dockerCopilot/internal/module"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/zeromicro/go-zero/core/logx"
)

var ErrUpdateInProgress = errors.New("该容器正在更新中")

const (
	// updateHealthWindow 新容器启动后的存活确认窗口；指数退避时不阻塞太久。
	updateHealthWindow = 12 * time.Second
	// updateHealthTick 存活确认的轮询间隔。
	updateHealthTick = 2 * time.Second
)

// awaitContainerHealthy 在窗口内轮询新容器状态，确认它持续运行。
// 容器不在运行（exited/dead/removed）时立即失败；窗口结束时仍在运行视为通过。
// inspect 查询失败不立即放弃（daemon 短暂无响应不应触发回滚），直到窗口耗尽。
func awaitContainerHealthy(ctx context.Context, cli containerAPI, id string, window, tick time.Duration) error {
	deadline := time.Now().Add(window)
	var lastErr error
	for {
		inspected, err := cli.ContainerInspect(ctx, id)
		if err != nil {
			lastErr = err
		} else {
			// 成功确认一次运行即清除此前的瞬时查询错误，避免窗口结束时误判回滚。
			lastErr = nil
		}
		if err == nil && (inspected.State == nil || !inspected.State.Running) {
			state := "unknown"
			if inspected.State != nil {
				state = inspected.State.Status
			}
			return fmt.Errorf("新容器未保持运行 (state=%s)", state)
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("存活确认期间无法查询容器状态: %w", lastErr)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(tick):
		}
	}
}

// containerAPI 存活确认所需的最小 Docker 只读接口，便于测试注入。
type containerAPI interface {
	ContainerInspect(ctx context.Context, id string) (types.ContainerJSON, error)
}

// ResolveRecordName 把路径参数解析成记录键（容器名）。
// 客户端可能传容器 ID，此时通过 inspect 取回名称，兼容两种调用方式。
func ResolveRecordName(ctx *svc.ServiceContext, idOrName string) string {
	if _, ok := ctx.UpdateRecords.Get(idOrName); ok {
		return idOrName
	}
	if inspected, err := ctx.DockerClient.ContainerInspect(context.Background(), idOrName); err == nil {
		name := inspected.Name
		if len(name) > 0 && name[0] == '/' {
			name = name[1:]
		}
		if _, ok := ctx.UpdateRecords.Get(name); ok {
			return name
		}
	}
	return idOrName
}

// setPhase 推进阶段并落盘。
func setPhase(serviceContext *svc.ServiceContext, rec *module.ContainerUpdateRecord, phase, message string, percent int) {
	rec.Phase = phase
	serviceContext.UpdateRecords.Update(rec.ContainerName, func(r *module.ContainerUpdateRecord) {
		r.Phase = phase
	})
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID:     rec.ID,
		Percentage: percent,
		Name:       rec.ContainerName,
		Message:    message,
		DetailMsg:  message,
		IsDone:     false,
	})
}

// watchCancel 每 200ms 检查一次取消意图，一旦置位立即取消 context，
// 使正在阻塞的镜像下载马上返回，而不必等下载完成。
func watchCancel(ctx *svc.ServiceContext, name string, cancel context.CancelFunc) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if ctx.UpdateRecords.IsCancelRequested(name) {
			cancel()
			return
		}
		latest, ok := ctx.UpdateRecords.Snapshot(name)
		if !ok || latest.Status != module.StatusRunning {
			cancel()
			return
		}
	}
}

// isCanceledErr 判断错误是否来自 context 取消（用户中断拉取）。
func isCanceledErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "context canceled") ||
		strings.Contains(msg, "context deadline exceeded") ||
		strings.Contains(msg, "operation was canceled")
}

// BeginUpdate 校验并发并创建更新记录。返回记录，后续由 UpdateContainer 推进。
func BeginUpdate(ctx *svc.ServiceContext, id, name, imageNameAndTag string) (*module.ContainerUpdateRecord, error) {
	if existing, ok := ctx.UpdateRecords.Get(name); ok && existing.Status == module.StatusRunning {
		return nil, ErrUpdateInProgress
	}
	inspected, err := ctx.DockerClient.ContainerInspect(context.Background(), id)
	if err != nil {
		return nil, err
	}
	originalName := inspected.Name
	if len(originalName) > 0 && originalName[0] == '/' {
		originalName = originalName[1:]
	}
	rec := &module.ContainerUpdateRecord{
		ID:              uuid.New().String(),
		ContainerName:   name,
		OriginalID:      inspected.ID,
		OriginalName:    originalName,
		OriginalImage:   inspected.Config.Image,
		ImageNameAndTag: imageNameAndTag,
		WasRunning:      inspected.State != nil && inspected.State.Running,
		Phase:           module.PhasePulling,
		Status:          module.StatusRunning,
	}
	ctx.UpdateRecords.Begin(rec)
	return rec, nil
}

// UpdateContainer 推进一次容器更新。
//
// 中断语义：只在镜像拉取阶段可中断（此时容器未被改动，直接停止即可）；
// 进入容器变更阶段（停止/改名/重建）后不可中断，更新会执行到底，
// 任一步失败都会把旧容器改回原名并恢复运行，不会留在半截状态。
func UpdateContainer(serviceContext *svc.ServiceContext, rec *module.ContainerUpdateRecord, delOldContainer bool) error {
	// 可取消的 context：cancel 接口置位后，正在进行的 ImagePull 读取会被立即打断。
	ctx, cancelUpdate := context.WithCancel(context.Background())
	defer cancelUpdate()
	go watchCancel(serviceContext, rec.ContainerName, cancelUpdate)

	cli := serviceContext.DockerClient
	name := rec.ContainerName

	fail := func(msg string, err error) error {
		serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
			r.Status = module.StatusFailed
			r.Phase = module.PhaseFailed
			r.Error = msg
		})
		serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
			TaskID: rec.ID, Percentage: 0, Name: name,
			Message: msg, DetailMsg: err.Error(), IsDone: true,
		})
		logx.Errorf("更新容器 %s 失败: %s: %v", name, msg, err)
		return err
	}

	// 1. 拉取镜像（唯一可中断的阶段）
	setPhase(serviceContext, rec, module.PhasePulling, "正在拉取新镜像", 10)
	reader, err := cli.ImagePull(ctx, rec.ImageNameAndTag, image.PullOptions{})
	if err != nil {
		if isCanceledErr(err) || serviceContext.UpdateRecords.IsCancelRequested(name) {
			return abortCanceled(serviceContext, rec)
		}
		return fail("拉取镜像失败", err)
	}
	if err := decodePullResp(reader, serviceContext, rec.ID); err != nil {
		if isCanceledErr(err) || serviceContext.UpdateRecords.IsCancelRequested(name) {
			return abortCanceled(serviceContext, rec)
		}
		return fail("拉取镜像失败", err)
	}

	// 2. 停止旧容器
	setPhase(serviceContext, rec, module.PhaseStopped, "正在停止容器", 30)
	timeout := 10
	if err := cli.ContainerStop(ctx, rec.OriginalID, container.StopOptions{
		Signal: "SIGINT", Timeout: &timeout,
	}); err != nil {
		return fail("停止容器失败", err)
	}

	// 3. 重命名旧容器
	setPhase(serviceContext, rec, module.PhaseRenamed, "正在备份旧容器", 40)
	renamedTo := name + "-" + time.Now().Format("2006-01-02-15-04-05")
	if err := cli.ContainerRename(ctx, rec.OriginalID, renamedTo); err != nil {
		return fail("重命名旧容器失败", err)
	}
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.RenamedTo = renamedTo
	})
	rec.RenamedTo = renamedTo

	// 4. 用新镜像创建同名容器
	setPhase(serviceContext, rec, module.PhaseCreated, "正在创建新容器", 60)
	inspected, err := cli.ContainerInspect(ctx, rec.OriginalID)
	if err != nil {
		return failWithRestore(serviceContext, rec, renamedTo, "获取容器信息失败", err)
	}
	config := inspected.Config
	config.Hostname = ""
	config.Image = rec.ImageNameAndTag
	networkingConfig := &network.NetworkingConfig{
		EndpointsConfig: inspected.NetworkSettings.Networks,
	}
	created, err := cli.ContainerCreate(ctx, config, inspected.HostConfig, networkingConfig, nil, name)
	if err != nil {
		return failWithRestore(serviceContext, rec, renamedTo, "创建新容器失败", err)
	}
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.NewContainerID = created.ID
	})
	rec.NewContainerID = created.ID

	// 5. 启动新容器
	setPhase(serviceContext, rec, module.PhaseStarted, "正在启动新容器", 80)
	if err := cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return failWithRestore(serviceContext, rec, renamedTo, "启动新容器失败", err)
	}

	// 5.5 存活确认：ContainerStart 成功只代表进程被创建，不代表服务可用。
	// 端口冲突、启动阶段 panic 等会让容器在几秒内退出；此时若已删除旧容器，
	// 服务会彻底下线（nas 上多次踩到）。等待一个短窗口确认容器仍在运行，
	// 失败则清理新容器并恢复旧容器，保证服务不中断。
	if err := awaitContainerHealthy(ctx, cli, created.ID, updateHealthWindow, updateHealthTick); err != nil {
		// 清理启动失败的新容器，再恢复旧容器
		_ = cli.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true})
		return failWithRestore(serviceContext, rec, renamedTo, "新容器启动后退出，已回滚到旧容器", err)
	}

	// 6. 完成：按 DelOldContainer 决定旧容器去留
	setPhase(serviceContext, rec, module.PhaseDone, "更新成功", 100)
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.Status = module.StatusSucceeded
		r.Phase = module.PhaseDone
	})
	if delOldContainer {
		if err := cli.ContainerRemove(ctx, rec.OriginalID, container.RemoveOptions{}); err != nil {
			logx.Errorf("删除旧容器 %s 失败: %v", renamedTo, err)
		}
	}
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID: rec.ID, Percentage: 100, Name: name,
		Message: "更新成功", DetailMsg: "更新成功", IsDone: true,
	})
	return nil
}

// abortCanceled 拉取阶段的中断：容器未被改动，直接标记取消。
func abortCanceled(serviceContext *svc.ServiceContext, rec *module.ContainerUpdateRecord) error {
	serviceContext.UpdateRecords.Update(rec.ContainerName, func(r *module.ContainerUpdateRecord) {
		r.Status = module.StatusCanceled
		r.Phase = module.PhaseCanceled
		r.Error = "用户中断更新"
		r.CancelRequested = false
	})
	rec.Status = module.StatusCanceled
	rec.Phase = module.PhaseCanceled
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID: rec.ID, Percentage: 0, Name: rec.ContainerName,
		Message: "已中断更新（容器未做任何改动）", DetailMsg: "用户中断更新", IsDone: true,
	})
	return nil
}

// RollbackLatestUpdate 把最近一次成功更新的容器回退到更新前保留的旧容器。
// 新容器会先改名保留，便于失败回退和事后排查；旧容器按更新前运行状态启动。
func RollbackLatestUpdate(serviceContext *svc.ServiceContext, idOrName string) (module.ContainerUpdateRecord, error) {
	name := ResolveRecordName(serviceContext, idOrName)
	rec, ok := serviceContext.UpdateRecords.Snapshot(name)
	if !ok || (rec.ID != idOrName && idOrName != name) {
		return rec, fmt.Errorf("未找到可回滚的更新记录")
	}
	if rec.Status != module.StatusSucceeded {
		return rec, fmt.Errorf("只有成功的更新才能回滚")
	}
	if rec.Phase == module.PhaseRollback {
		return rec, fmt.Errorf("回滚正在进行中，请勿重复操作")
	}
	if rec.RenamedTo == "" {
		return rec, fmt.Errorf("更新时没有保留旧容器，无法回滚")
	}

	bg := context.Background()
	cli := serviceContext.DockerClient
	current, err := cli.ContainerInspect(bg, rec.ContainerName)
	if err != nil {
		return rec, fmt.Errorf("未找到当前容器: %w", err)
	}
	old, err := cli.ContainerInspect(bg, rec.RenamedTo)
	if err != nil {
		return rec, fmt.Errorf("旧容器备份不存在或已删除: %w", err)
	}

	// 原子占位：Update 在存储锁内执行，并发回滚只有一个能占到 PhaseRollback。
	claimed := true
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		if r.Phase == module.PhaseRollback {
			claimed = false
			return
		}
		r.Phase = module.PhaseRollback
	})
	if !claimed {
		return rec, fmt.Errorf("回滚正在进行中，请勿重复操作")
	}
	// 失败路径归还占位（恢复为更新完成态），保证可以重试；
	// 成功路径 Phase 已改为 PhaseRollbackDone，此操作为空。
	defer func() {
		serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
			if r.Phase == module.PhaseRollback {
				r.Phase = module.PhaseDone
			}
		})
	}()
	quarantined := rec.ContainerName + "-rollback-" + time.Now().Format("2006-01-02-15-04-05")
	restoreQuarantine := func(restoreErr error) error {
		// 旧容器此时可能已占用原名（启动旧容器失败的场景）：
		// 先把它挪回备份名腾出原名再还原新容器；挪不回去说明原名本来就空闲。
		_ = cli.ContainerRename(bg, old.ID, rec.RenamedTo)
		if e := cli.ContainerRename(bg, current.ID, rec.ContainerName); e != nil {
			return fmt.Errorf("%v；恢复新容器名失败: %v", restoreErr, e)
		}
		if current.State != nil && current.State.Running {
			if e := cli.ContainerStart(bg, current.ID, container.StartOptions{}); e != nil &&
				!strings.Contains(e.Error(), "already running") {
				return fmt.Errorf("%v；恢复新容器运行失败: %v", restoreErr, e)
			}
		}
		return restoreErr
	}

	if current.State != nil && current.State.Running {
		timeout := 10
		if err := cli.ContainerStop(bg, current.ID, container.StopOptions{
			Signal: "SIGINT", Timeout: &timeout,
		}); err != nil {
			return rec, fmt.Errorf("停止当前容器失败: %w", err)
		}
	}
	if err := cli.ContainerRename(bg, current.ID, quarantined); err != nil {
		return rec, fmt.Errorf("保留当前容器失败: %w", err)
	}
	if err := cli.ContainerRename(bg, old.ID, rec.ContainerName); err != nil {
		return rec, restoreQuarantine(fmt.Errorf("恢复旧容器名失败: %w", err))
	}
	if rec.WasRunning {
		if err := cli.ContainerStart(bg, old.ID, container.StartOptions{}); err != nil &&
			!strings.Contains(err.Error(), "already running") {
			return rec, restoreQuarantine(fmt.Errorf("启动旧容器失败: %w", err))
		}
	}

	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.Status = module.StatusRolledBack
		r.Phase = module.PhaseRollbackDone
		r.RolledBackAt = time.Now()
		r.RolledBackNewContainerID = current.ID
	})
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID: rec.ID, Percentage: 100, Name: name,
		Message: "已回滚到更新前版本", DetailMsg: quarantined, IsDone: true,
	})
	rolledBack, _ := serviceContext.UpdateRecords.Snapshot(name)
	return rolledBack, nil
}

// failWithRestore 变更阶段的失败恢复：把旧容器改回原名并恢复运行。
// 只做改名还原（不做重建），足以消除该阶段的半截状态。
func failWithRestore(serviceContext *svc.ServiceContext, rec *module.ContainerUpdateRecord, renamedTo, msg string, err error) error {
	bg := context.Background()
	restoreErr := error(nil)
	if renamedTo != "" {
		if e := serviceContext.DockerClient.ContainerRename(bg, rec.OriginalID, rec.ContainerName); e != nil {
			restoreErr = fmt.Errorf("恢复旧容器名失败: %v", e)
		}
	}
	if restoreErr == nil && rec.WasRunning {
		if e := serviceContext.DockerClient.ContainerStart(bg, rec.OriginalID, container.StartOptions{}); e != nil {
			// 已在运行的容器报 already running，不是错误
			if !strings.Contains(e.Error(), "already running") {
				restoreErr = fmt.Errorf("恢复旧容器运行失败: %v", e)
			}
		}
	}
	if restoreErr != nil {
		msg = msg + "；" + restoreErr.Error()
	}
	serviceContext.UpdateRecords.Update(rec.ContainerName, func(r *module.ContainerUpdateRecord) {
		r.Status = module.StatusFailed
		r.Phase = module.PhaseFailed
		r.Error = msg
	})
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID: rec.ID, Percentage: 0, Name: rec.ContainerName,
		Message: msg, DetailMsg: err.Error(), IsDone: true,
	})
	logx.Errorf("更新容器 %s 失败: %s: %v", rec.ContainerName, msg, err)
	return err
}

// decodePullResp 消费拉取进度流，把状态写进任务进度。
func decodePullResp(reader io.Reader, ctx *svc.ServiceContext, taskID string) (err error) {
	decoder := json.NewDecoder(reader)
	for {
		var msg dockerMsgType.JSONMessage
		if err = decoder.Decode(&msg); err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("拉取镜像失败: %w", err)
		}
		if msg.Error != nil {
			return fmt.Errorf("拉取镜像失败: %w", msg.Error)
		}
		detail := fmt.Sprintf("进度%s", msg.Status)
		if msg.Progress != nil {
			detail = fmt.Sprintf("进度%s: %s", msg.Status, msg.Progress.String())
		}
		ctx.UpdateProgress(taskID, svc.TaskProgress{
			TaskID: taskID, Percentage: 25, Message: detail, DetailMsg: detail,
		})
	}
}

// migratorLabel 打在自更新迁移器容器上，供启动时清理识别。
const migratorLabel = "dockercopilot.migrator"

// IsSelfContainer 判断目标容器是否就是 DC 服务自身所在的容器。
// DC 在容器内运行时 hostname 是短容器 ID，据此 inspect 反查完整 ID 比对；
// 裸机运行（hostname 不是容器 ID）时恒为 false，常规更新路径不受影响。
func IsSelfContainer(serviceContext *svc.ServiceContext, containerID string) bool {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return false
	}
	self, err := serviceContext.DockerClient.ContainerInspect(context.Background(), hostname)
	if err != nil {
		return false
	}
	return self.ID == containerID ||
		strings.HasPrefix(self.ID, containerID) ||
		strings.HasPrefix(containerID, self.ID)
}

// selfSwapScript 生成迁移器容器执行的安全交换脚本。
// 顺序刻意安排为「停旧 → 备份改名 → 换名 → 启新 → 存活确认」：
// 任一环节失败都会把旧容器改回原名并恢复运行；宿主机中途重启时
// 两个容器都有 unless-stopped 策略，旧容器会随 daemon 恢复，服务不丢。
// delOld 为 true 时交换成功后删除备份容器。
func selfSwapScript(oldID, bakName, newID, newName string, delOld bool) string {
	delOldLine := ""
	if delOld {
		delOldLine = "docker rm " + bakName + " 2>/dev/null || true\n"
	}
	return `
docker stop -t 30 ` + oldID + `
docker rename ` + oldID + ` ` + bakName + `
docker rename ` + newID + ` ` + newName + `
docker start ` + newName + `
ok=""
i=0
while [ "$i" -lt 18 ]; do
  sleep 5
  st=$(docker inspect -f '{{.State.Status}}' ` + newName + ` 2>/dev/null || echo missing)
  if [ "$st" != "running" ]; then continue; fi
  h=$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}healthy{{end}}' ` + newName + ` 2>/dev/null || echo healthy)
  if [ "$h" = "healthy" ] || [ "$h" = "none" ]; then ok=1; break; fi
  if [ "$h" = "unhealthy" ]; then break; fi
  i=$((i+1))
done
if [ "$ok" != "1" ]; then
  docker stop -t 20 ` + newName + ` 2>/dev/null || true
  docker rm -f ` + newName + ` 2>/dev/null || true
  docker rename ` + bakName + ` ` + newName + ` 2>/dev/null || true
  docker start ` + newName + ` 2>/dev/null || true
  echo MIGRATION_ROLLBACK
  exit 1
fi
` + delOldLine + `echo MIGRATION_OK
`
}

// UpdateSelfViaMigrator 以"迁移器容器"安全交换 DC 自身镜像。
//
// 常规更新在「停止旧容器」一步会连带杀死更新进程（更新进程就跑在被更新的
// 容器里），这是 NAS 上多次「服务重启，更新未完成」的根因。安全交换把
// 停旧/备份改名/换名/启新/存活确认交给一个独立的一次性迁移器容器执行：
//
//  1. 拉取新镜像（本进程执行，唯一可中断阶段）；
//  2. 按旧容器配置克隆创建新容器（暂不启动，名 <name>-updating）；
//  3. 派发迁移器容器（host 网络 + docker.sock，复用当前镜像自带的 docker CLI），
//     由它完成交换并在新容器不健康时自动回滚旧容器；
//  4. 本进程在迁移器停掉旧容器时随之终止，更新结果由下次启动时的
//     migratorChecker 对账逻辑判定（成功/失败）。
func UpdateSelfViaMigrator(serviceContext *svc.ServiceContext, rec *module.ContainerUpdateRecord, delOldContainer bool) error {
	ctx, cancelUpdate := context.WithCancel(context.Background())
	defer cancelUpdate()
	go watchCancel(serviceContext, rec.ContainerName, cancelUpdate)

	cli := serviceContext.DockerClient
	name := rec.ContainerName

	fail := func(msg string, err error) error {
		serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
			r.Status = module.StatusFailed
			r.Phase = module.PhaseFailed
			r.Error = msg
		})
		serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
			TaskID: rec.ID, Percentage: 0, Name: name,
			Message: msg, DetailMsg: err.Error(), IsDone: true,
		})
		logx.Errorf("自更新容器 %s 失败: %s: %v", name, msg, err)
		return err
	}

	// 1. 拉取镜像（唯一可中断阶段）
	setPhase(serviceContext, rec, module.PhasePulling, "正在拉取新镜像", 10)
	reader, err := cli.ImagePull(ctx, rec.ImageNameAndTag, image.PullOptions{})
	if err != nil {
		if isCanceledErr(err) || serviceContext.UpdateRecords.IsCancelRequested(name) {
			return abortCanceled(serviceContext, rec)
		}
		return fail("拉取镜像失败", err)
	}
	if err := decodePullResp(reader, serviceContext, rec.ID); err != nil {
		if isCanceledErr(err) || serviceContext.UpdateRecords.IsCancelRequested(name) {
			return abortCanceled(serviceContext, rec)
		}
		return fail("拉取镜像失败", err)
	}

	// 2. 按旧容器配置克隆创建新容器（暂不启动；迁移成功后由迁移器启动）。
	//    克隆保留 unless-stopped 重启策略：迁移中途宿主机重启时，
	//    旧容器会随 daemon 恢复运行，服务不会停留在下线状态。
	setPhase(serviceContext, rec, module.PhaseCreated, "正在准备新容器", 40)
	inspected, err := cli.ContainerInspect(ctx, rec.OriginalID)
	if err != nil {
		return fail("获取容器信息失败", err)
	}
	newCfg := *inspected.Config
	newCfg.Hostname = ""
	newCfg.Image = rec.ImageNameAndTag
	newHostCfg := *inspected.HostConfig
	networkingConfig := &network.NetworkingConfig{
		EndpointsConfig: inspected.NetworkSettings.Networks,
	}
	// 新容器名加后缀避开正在运行的旧容器；换名交给迁移器
	newName := name + "-updating"
	created, err := cli.ContainerCreate(ctx, &newCfg, &newHostCfg, networkingConfig, nil, newName)
	if err != nil {
		return fail("创建新容器失败", err)
	}
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.NewContainerID = created.ID
	})
	rec.NewContainerID = created.ID

	// 3. 派发迁移器容器。派发后本进程随时可能被停掉：
	//    记录已逐步落盘（Phase/RenamedTo/NewContainerID），不再依赖内存状态。
	bakName := name + "-bak-" + time.Now().Format("2006-01-02-15-04-05")
	serviceContext.UpdateRecords.Update(name, func(r *module.ContainerUpdateRecord) {
		r.Phase = module.PhaseMigrating
		r.RenamedTo = bakName
	})
	rec.Phase = module.PhaseMigrating
	rec.RenamedTo = bakName

	script := selfSwapScript(rec.OriginalID, bakName, created.ID, name, delOldContainer)
	migHostCfg := &container.HostConfig{
		Binds:       []string{"/var/run/docker.sock:/var/run/docker.sock"},
		NetworkMode: container.NetworkMode("host"),
	}
	migCfg := &container.Config{
		// 当前镜像必在本地且自带 docker CLI；新镜像可用性由迁移器验证
		Image:  rec.OriginalImage,
		Cmd:    []string{"/bin/sh", "-c", script},
		Labels: map[string]string{migratorLabel: rec.ID},
	}
	migrator, err := cli.ContainerCreate(context.Background(), migCfg, migHostCfg, nil, nil, name + "-migrator")
	if err != nil {
		// 迁移器创建失败时旧容器尚未被触碰，清理半成品新容器后按普通失败处理
		_ = cli.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true})
		return fail("创建迁移器失败（旧容器未受影响）", err)
	}
	if err := cli.ContainerStart(context.Background(), migrator.ID, container.StartOptions{}); err != nil {
		_ = cli.ContainerRemove(context.Background(), created.ID, container.RemoveOptions{Force: true})
		_ = cli.ContainerRemove(context.Background(), migrator.ID, container.RemoveOptions{Force: true})
		return fail("启动迁移器失败（旧容器未受影响）", err)
	}

	// 迁移器接管后续流程：本进程将在旧容器被停掉时终止。
	// 任务进度置为完成避免 UI 悬挂；记录保持 running+migrating，等重启后的对账改判。
	serviceContext.UpdateProgress(rec.ID, svc.TaskProgress{
		TaskID: rec.ID, Percentage: 100, Name: name,
		Message:   "已派发迁移器，服务重启后自动确认结果",
		DetailMsg: "更新由迁移器容器执行，结果以下次启动后的服务状态为准",
		IsDone:    true,
	})
	logx.Infof("更新容器 %s：迁移器 %s 已派发，等待交换完成", name, migrator.ID[:12])
	return nil
}

// CleanupSelfMigrators 清理历史遗留的迁移器容器：
// 已退出的直接删除；仍在运行的（理论上只在交换瞬间存在）跳过下次再清。
// 在服务启动时调用一次。
func CleanupSelfMigrators(serviceContext *svc.ServiceContext) {
	list, err := serviceContext.DockerClient.ContainerList(context.Background(), container.ListOptions{
		All:     true,
		Filters: filters.NewArgs(filters.Arg("label", migratorLabel)),
	})
	if err != nil {
		logx.Errorf("清理迁移器容器失败: %v", err)
		return
	}
	for _, item := range list {
		if item.State == "running" {
			continue
		}
		if err := serviceContext.DockerClient.ContainerRemove(context.Background(), item.ID, container.RemoveOptions{Force: true}); err != nil {
			logx.Errorf("清理迁移器容器 %s 失败: %v", item.ID[:12], err)
			continue
		}
		logx.Info("已清理迁移器容器 " + item.ID[:12])
	}
}
