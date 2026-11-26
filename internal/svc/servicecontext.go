package svc

import (
	"context"
	"path/filepath"
	"sync"

	"github.com/docker/docker/client"
	"github.com/onlyLTY/dockerCopilot/internal/audit"
	"github.com/onlyLTY/dockerCopilot/internal/config"
	"github.com/onlyLTY/dockerCopilot/internal/eventbus"
	"github.com/onlyLTY/dockerCopilot/internal/module"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/composefile"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/releasewatch"
	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/rest"
)

type ServiceContext struct {
	Config                     config.Config
	CookieCheckMiddleware      rest.Middleware
	Jwtuuid                    string
	BearerTokenCheckMiddleware rest.Middleware
	JwtSecret                  string
	PortainerJwt               string
	HubImageInfo               *module.ImageUpdateData
	IndexCheckMiddleware       rest.Middleware
	ProgressStore              ProgressStoreType
	DockerClient               *client.Client
	ContainerStatsCache        *module.ContainerStatsCache
	UpdateRecords              *module.UpdateRecordStore
	ComposeStore               *composefile.Store
	ComposeExecutor            *composefile.Executor
	ReleaseStore               *releasewatch.Store
	ReleaseWatcher             *releasewatch.Watcher
	Audit                      *audit.Store
	Events                     *eventbus.Bus
	mu                         sync.Mutex
}

type TaskProgress struct {
	TaskID     string
	Percentage int
	Message    string
	Name       string
	DetailMsg  string
	IsDone     bool
}

type ProgressStoreType map[string]TaskProgress

func NewServiceContext(c config.Config) *ServiceContext {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		logx.Errorf("Unable to create docker client: %s", err)
	}

	releaseStore := releasewatch.NewStore(c.ReleaseWatchDataDir())
	checker := releasewatch.NewChecker(releaseStore, c.ReleaseWatch.GitHubToken)
	watcher := releasewatch.NewWatcher(checker, c.CheckInterval())

	events := eventbus.New()
	updateRecords := module.NewUpdateRecordStore(updateRecordPath(c))
	updateRecords.SetOnChange(func(record module.ContainerUpdateRecord) {
		events.Publish("task", map[string]any{
			"type": "container-update",
			"task": record,
		})
	})
	// 自更新迁移器交换的启动对账：遗留的 running+migrating 记录
	// 以「更新后的容器在跑且镜像一致」判定成功，否则改判失败。
	updateRecords.SetMigratorChecker(func(record module.ContainerUpdateRecord) (bool, string) {
		if cli == nil {
			return false, "docker 客户端不可用"
		}
		inspected, err := cli.ContainerInspect(context.Background(), record.ContainerName)
		if err != nil {
			return false, "找不到更新后的容器"
		}
		if !inspected.State.Running {
			return false, "更新后的容器未在运行"
		}
		if inspected.Config != nil && inspected.Config.Image != record.ImageNameAndTag {
			return false, "容器镜像与目标不一致: " + inspected.Config.Image
		}
		return true, ""
	})

	// 执行器需要 docker client 精确识别容器归属，避免误删其他 compose 文件的容器
	composeExecutor := composefile.NewExecutor(c.ComposeDir())
	if cli != nil {
		composeExecutor = composeExecutor.WithDockerClient(cli)
	}

	return &ServiceContext{
		Config:              c,
		HubImageInfo:        module.NewImageCheck(),
		ProgressStore:       make(ProgressStoreType),
		DockerClient:        cli,
		ContainerStatsCache: module.NewContainerStatsCache(),
		UpdateRecords:       updateRecords,
		// 与执行器共用同一 Store：采纳切换与文件读写共享一把锁，避免并发写。
		ComposeStore:    composeExecutor.Store(),
		ComposeExecutor: composeExecutor,
		ReleaseStore:    releaseStore,
		ReleaseWatcher:  watcher,
		Audit:           audit.NewStore(filepath.Join(c.ReleaseWatchDataDir(), "audit-log.json")),
		Events:          events,
	}
}

func (ctx *ServiceContext) ForEachProgress(fn func(taskID string, progress TaskProgress)) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	for taskID, progress := range ctx.ProgressStore {
		fn(taskID, progress)
	}
}

func (ctx *ServiceContext) UpdateProgress(taskID string, progress TaskProgress) {
	ctx.mu.Lock()
	ctx.ProgressStore[taskID] = progress
	ctx.mu.Unlock()
	if ctx.Events != nil {
		ctx.Events.Publish("task", map[string]any{
			"type": "operation",
			"task": progress,
		})
	}
}

func (ctx *ServiceContext) GetProgress(taskID string) (TaskProgress, bool) {
	ctx.mu.Lock()
	defer ctx.mu.Unlock()
	progress, ok := ctx.ProgressStore[taskID]
	return progress, ok
}

// updateRecordPath 更新记录落在与关注列表相同的数据目录，随容器卷持久化。
func updateRecordPath(c config.Config) string {
	return filepath.Join(c.ReleaseWatchDataDir(), "container-updates.json")
}
