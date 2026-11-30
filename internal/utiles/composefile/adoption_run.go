package composefile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/zeromicro/go-zero/core/logx"
)

// 采纳切换的阶段，用于任务进度展示。
const (
	adoptPhasePrepare = iota
	adoptPhaseBackedUp
	adoptPhaseCreated
	adoptPhaseHealthy
)

// adoptionHealthWindow 切换后等待新容器进入运行状态的窗口。
const adoptionHealthWindow = 60 * time.Second

// adoptionVariables 返回配置里未带默认值的 ${VAR} 引用。
func adoptionVariables(content string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, match := range variablePattern.FindAllStringSubmatch(content, -1) {
		if match[2] != "" || seen[match[1]] {
			continue
		}
		seen[match[1]] = true
		keys = append(keys, match[1])
	}
	return keys
}

// dangerousEnvKeys 不允许传给 compose 子进程：它们能改变动态链接器或解释器行为。
var dangerousEnvKeys = map[string]bool{
	"LD_PRELOAD": true, "LD_LIBRARY_PATH": true, "LD_AUDIT": true, "LD_DEBUG": true,
	"BASH_ENV": true, "ENV": true, "IFS": true, "SHELL": true, "PROMPT_COMMAND": true,
	"PYTHONSTARTUP": true, "PYTHONPATH": true, "NODE_OPTIONS": true, "PERL5OPT": true,
}

// AdoptionEnv 汇总采纳配置的变量来源：stacks/.env 为主，源容器环境为辅。
// 只返回配置实际引用且非危险的键，用于校验与切换，不落盘。
func (e *Executor) AdoptionEnv(ctx context.Context, sourceID, content string) (map[string]string, error) {
	if e.docker == nil {
		return nil, errors.New("Docker 客户端不可用")
	}
	env := e.store.loadDotenv()
	inspected, err := e.docker.ContainerInspect(ctx, sourceID)
	if err != nil {
		return nil, errors.New("读取原容器环境变量失败")
	}
	if inspected.Config != nil {
		for _, entry := range inspected.Config.Env {
			if key, value, ok := strings.Cut(entry, "="); ok && key != "" {
				if _, exists := env[key]; !exists {
					env[key] = value
				}
			}
		}
	}
	out := make(map[string]string, len(env))
	for _, key := range adoptionVariables(content) {
		if dangerousEnvKeys[key] {
			continue
		}
		if value, ok := env[key]; ok {
			out[key] = value
		}
	}
	return out, nil
}

// AdoptOutcome 一次采纳切换的可审计结果。
type AdoptOutcome struct {
	BackupContainer string `json:"backupContainer"`
	NewContainerID  string `json:"newContainerId,omitempty"`
	RolledBack      bool   `json:"rolledBack"`
	Steps           []JobStep `json:"steps"`
}

// AdoptContainer 用 Docker API 完成切换：源容器改名备份 → 按同一配置创建带
// compose 标签的新容器 → 启动 → 健康确认。任一阶段失败都删除新容器并恢复源容器。
//
// 为什么不用 compose CLI：接管涉及停止正在运行的容器，用 API 能精确控制每一步
// 与回滚点，也避免把容器名等参数交给外部进程解释。
func (e *Executor) AdoptContainer(ctx context.Context, preview *AdoptionPreview,
	filename string, progress func(percent int, message string)) (*AdoptOutcome, error) {
	if e.docker == nil {
		return nil, errors.New("Docker 客户端不可用")
	}
	if preview == nil || preview.source.ID == "" {
		return nil, errors.New("采纳预览不完整")
	}
	if !isExecutableFilename(filename) {
		return nil, errors.New("非法的 compose 文件名")
	}
	preview.Filename = filename
	report := progress
	if report == nil {
		report = func(int, string) {}
	}
	sourceName := strings.TrimPrefix(preview.source.Name, "/")
	backupName := preview.BackupName()
	outcome := &AdoptOutcome{BackupContainer: backupName, Steps: make([]JobStep, 0, 5)}
	step := func(text string) {
		outcome.Steps = append(outcome.Steps, JobStep{Stage: "adopt", Status: "success", Message: text})
	}

	report(10, "复核原容器状态")
	source, err := e.docker.ContainerInspect(ctx, preview.source.ID)
	if err != nil {
		return outcome, fmt.Errorf("原容器不存在或不可读: %w", err)
	}
	if err := checkAdoptionTarget(source); err != nil {
		return outcome, err
	}

	backup, err := e.backupLabels(source.Config, preview)
	if err != nil {
		return outcome, err
	}

	report(30, "备份原容器")
	if err := e.docker.ContainerRename(ctx, source.ID, backupName); err != nil {
		return outcome, fmt.Errorf("备份原容器失败（原容器未改动）: %w", err)
	}
	step("原容器已改名为 " + backupName)
	timeout := 30
	if err := e.docker.ContainerStop(ctx, source.ID, container.StopOptions{Timeout: &timeout}); err != nil {
		_ = e.docker.ContainerRename(context.Background(), source.ID, sourceName)
		outcome.Steps = append(outcome.Steps, JobStep{Stage: "adopt", Status: "warning",
			Message: "停止原容器失败，已改回原名"})
		return outcome, fmt.Errorf("停止原容器失败: %w", err)
	}

	report(50, "创建新容器")
	newCfg := *source.Config
	newCfg.Labels = backup
	newCfg.Hostname = ""
	hostCfg := *source.HostConfig
	netCfg := &network.NetworkingConfig{}
	if source.NetworkSettings != nil && len(source.NetworkSettings.Networks) > 0 {
		netCfg.EndpointsConfig = source.NetworkSettings.Networks
	}
	created, err := e.docker.ContainerCreate(ctx, &newCfg, &hostCfg, netCfg, nil, sourceName)
	if err != nil {
		return e.rollbackAdoption(ctx, outcome, source.ID, sourceName, fmt.Errorf("创建新容器失败: %w", err))
	}
	outcome.NewContainerID = created.ID
	step("新容器已按原配置创建（" + created.ID[:12] + "）")

	report(70, "启动新容器")
	if err := e.docker.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return e.rollbackAdoption(ctx, outcome, source.ID, sourceName, fmt.Errorf("启动新容器失败: %w", err))
	}
	step("新容器已启动")

	report(85, "确认容器健康")
	if err := e.awaitAdoptedHealthy(ctx, created.ID); err != nil {
		return e.rollbackAdoption(ctx, outcome, source.ID, sourceName, fmt.Errorf("新容器未进入运行状态: %w", err))
	}
	step("新容器运行状态已确认")

	report(100, "采纳完成")
	logx.Infof("采纳完成：%s 已由 compose 栈 %s 接管（备份 %s）", sourceName, filename, backupName)
	return outcome, nil
}

// backupLabels 生成新容器的标签：保留业务标签，替换 compose 归属标签，
// 让后续 compose 命令把新容器识别为当前文件的服务实例。
func (e *Executor) backupLabels(cfg *container.Config, preview *AdoptionPreview) (map[string]string, error) {
	if cfg == nil {
		return nil, errors.New("原容器配置为空")
	}
	labels := make(map[string]string, len(cfg.Labels)+8)
	for key, value := range cfg.Labels {
		if strings.HasPrefix(key, "com.docker.compose.") || strings.HasPrefix(key, "com.docker.swarm.") {
			continue
		}
		labels[key] = value
	}
	labels[labelProject] = preview.ProjectName
	labels[labelService] = preview.ServiceName
	labels[labelConfigFiles] = e.composeFilePath(preview.Filename)
	labels["com.docker.compose.project.working_dir"] = e.workDir
	labels["com.docker.compose.container-number"] = "1"
	labels["com.docker.compose.oneoff"] = "False"
	return labels, nil
}

// rollbackAdoption 删除新容器并把备份容器改回原名启动。
func (e *Executor) rollbackAdoption(ctx context.Context, outcome *AdoptOutcome,
	sourceID, sourceName string, cause error) (*AdoptOutcome, error) {
	bg := context.Background()
	outcome.RolledBack = true
	if outcome.NewContainerID != "" {
		if err := e.docker.ContainerRemove(bg, outcome.NewContainerID, container.RemoveOptions{Force: true}); err != nil {
			logx.Errorf("采纳回滚：删除新容器失败: %v", err)
		}
	}
	if err := e.docker.ContainerRename(bg, sourceID, sourceName); err != nil {
		outcome.Steps = append(outcome.Steps, JobStep{Stage: "adopt", Status: "failed",
			Message: "恢复原容器名失败，请手动执行 docker rename " + outcome.BackupContainer + " " + sourceName})
		return outcome, fmt.Errorf("%w；且恢复原容器名失败: %v", cause, err)
	}
	if err := e.docker.ContainerStart(bg, sourceID, container.StartOptions{}); err != nil {
		outcome.Steps = append(outcome.Steps, JobStep{Stage: "adopt", Status: "failed",
			Message: "原容器已改名但启动失败，请手动启动 " + sourceName})
		return outcome, fmt.Errorf("%w；且恢复原容器运行失败: %v", cause, err)
	}
	outcome.Steps = append(outcome.Steps, JobStep{Stage: "adopt", Status: "warning",
		Message: "已回滚：原容器（" + sourceName + "）恢复运行"})
	return outcome, cause
}

// awaitAdoptedHealthy 在窗口内确认新容器运行；配置了健康检查时以 healthy 为准。
func (e *Executor) awaitAdoptedHealthy(ctx context.Context, id string) error {
	start := time.Now()
	deadline := start.Add(adoptionHealthWindow)
	for {
		inspectCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		detail, err := e.docker.ContainerInspect(inspectCtx, id)
		cancel()
		if err != nil {
			return errors.New("读取新容器状态失败")
		}
		if detail.State != nil {
			state := detail.State
			switch {
			case !state.Running && state.Status == "exited":
				return fmt.Errorf("容器已退出（exit %d）", state.ExitCode)
			case state.Running && state.Health != nil && state.Health.Status == "healthy":
				return nil
			case state.Running && state.Health != nil && state.Health.Status == "unhealthy":
				return errors.New("健康检查失败")
			case state.Running && state.Health == nil && time.Since(start) > 5*time.Second:
				return nil
			}
		}
		if time.Now().After(deadline) {
			if detail.State != nil && detail.State.Running {
				return nil
			}
			return errors.New("等待超时")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
