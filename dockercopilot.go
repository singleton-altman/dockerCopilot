package main

import (
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"go/types"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/audit"
	"github.com/onlyLTY/dockerCopilot/internal/config"
	"github.com/onlyLTY/dockerCopilot/internal/handler"
	"github.com/onlyLTY/dockerCopilot/internal/mcp"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/taskcenter"
	"github.com/onlyLTY/dockerCopilot/internal/utiles"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/logoshare"
	"github.com/robfig/cron/v3"
	"github.com/zeromicro/go-zero/core/conf"
	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/httpx"
	"github.com/zeromicro/go-zero/rest/pathvar"
	"github.com/zeromicro/x/errors"
	xhttp "github.com/zeromicro/x/http"
)

//go:embed front/*
var embeddedFront embed.FS

var configFile = flag.String("f", "etc/dockerCopilot.yaml", "the config file")

type UnauthorizedResponse struct {
	Code int                    `json:"code"`
	Msg  string                 `json:"msg"`
	Data map[string]interface{} `json:"data"`
}

func main() {
	logDir := "./logs"
	ErrSetupLog := SetupLog(logDir)
	if ErrSetupLog != nil {
		logx.Errorf("failed to setup log: %v", ErrSetupLog)
		os.Exit(1)
	}
	logx.SetLevel(logx.InfoLevel)

	flag.Parse()
	config.ApplyEnvDefaults()
	var c config.Config
	err := conf.Load(*configFile, &c, conf.UseEnv())
	if err != nil {
		logx.Errorf("无法加载配置文件出错: %v", err)
		os.Exit(1)
	}
	if !c.SecretKeyValid() {
		logx.Errorf("请确认secretKey设置正确，要求非纯数字且大于八位")
		os.Exit(1)
	}
	server := rest.MustNewServer(c.RestConf, rest.WithCors("*"), rest.WithUnauthorizedCallback(
		func(w http.ResponseWriter, r *http.Request, err error) {
			response := UnauthorizedResponse{
				Code: http.StatusUnauthorized, // 401
				Msg:  "未授权",
				Data: map[string]interface{}{},
			}
			httpx.WriteJson(w, http.StatusUnauthorized, response)
		}))
	defer server.Stop()
	ctx := svc.NewServiceContext(c)
	// 清理历史遗留的自更新迁移器容器（已退出的删除，运行中的跳过）
	utiles.CleanupSelfMigrators(ctx)
	// 远程版本后台缓存刷新：/api/version?type=remote 不再阻塞在境外请求上
	utiles.StartRemoteVersionRefresher(context.Background())
	// 回收站只保留 30 天内的软删除文件，避免无限堆积
	if removed, err := ctx.ComposeStore.PurgeTrash(30 * 24 * time.Hour); err != nil {
		logx.Errorf("清理过期 compose 回收站失败: %v", err)
	} else if len(removed) > 0 {
		logx.Infof("已清理 %d 个过期的 compose 回收站文件", len(removed))
	}
	server.Use(rest.ToMiddleware(audit.Middleware(ctx.Audit)))

	// 启动关注仓库的发布监控（后台定时检查）
	ctx.ReleaseWatcher.Start()
	defer ctx.ReleaseWatcher.Stop()

	// 启动内置 compose 执行器：消费 .queue 里的执行请求，
	// 容器内通过挂载的 docker.sock 执行，无需宿主机侧 watcher
	if c.Compose.BuiltinExecutor {
		// 探测 stacks 目录的宿主机真实路径，用于把相对挂载改写为宿主机绝对路径
		if hostDir := utiles.DetectHostComposeDir(ctx); hostDir != "" {
			logx.Infof("compose 目录宿主机路径: %s", hostDir)
			ctx.ComposeExecutor.SetHostProjectDir(hostDir)
		} else {
			logx.Info("未探测到 compose 目录的宿主机路径，相对挂载将按容器内路径解析")
		}
		ctx.ComposeExecutor.Start(context.Background())
	}

	// Ensure data directory and config exist (Auto-init)
	dataDir := "/data/config/image"
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		logx.Errorf("Failed to create data directory: %v", err)
	}
	// 备份目录自动创建：全新安装时备份管理页直接可用，无需先手动创建一次备份
	if err := os.MkdirAll(utiles.BackupDir(), 0755); err != nil {
		logx.Errorf("Failed to create backup directory: %v", err)
	}

	imageLogosPath := "/data/config/imageLogos.js"
	if _, err := os.Stat(imageLogosPath); os.IsNotExist(err) {
		defaultConfig := []byte(`// 自定义镜像logo配置
export const customImageLogos = {
};
`)
		if err := os.WriteFile(imageLogosPath, defaultConfig, 0644); err != nil {
			logx.Errorf("Failed to create default imageLogos.js: %v", err)
		}
	}

	list, err := utiles.GetImagesList(ctx)
	if err != nil {
		logx.Errorf("panic获取镜像列表出错: %v", err)
		panic(err)
	}
	go ctx.HubImageInfo.CheckUpdate(list)
	corndanmu := cron.New(cron.WithParser(cron.NewParser(
		cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
	)))
	_, err = corndanmu.AddFunc("30 * * * *", func() {
		list, err := utiles.GetImagesList(ctx)
		if err != nil {
			logx.Errorf("panic获取镜像列表出错: %v", err)
			panic(err)
		}
		ctx.HubImageInfo.CheckUpdate(list)
	})
	if err != nil {
		logx.Errorf("panic添加定时任务出错: %v", err)
		panic(err)
	}
	corndanmu.Start()
	defer corndanmu.Stop()
	httpx.SetErrorHandler(func(err error) (int, any) {
		switch e := err.(type) {
		case *errors.CodeMsg:
			return http.StatusOK, xhttp.BaseResponse[types.Nil]{
				Code: e.Code,
				Msg:  e.Msg,
			}
		default:
			return http.StatusOK, xhttp.BaseResponse[types.Nil]{
				Code: 50000,
				Msg:  err.Error(),
			}
		}
	})
	handler.RegisterHandlers(server, ctx)
	server.AddRoutes([]rest.Route{
		{
			Method:  http.MethodGet,
			Path:    "/tasks",
			Handler: taskcenter.Handler(ctx),
		},
		{
			Method:  http.MethodGet,
			Path:    "/events",
			Handler: taskcenter.StreamHandler(ctx, ctx.Events),
		},
		{
			Method:  http.MethodGet,
			Path:    "/audit",
			Handler: audit.Handler(ctx.Audit),
		},
	}, rest.WithJwt(ctx.Config.Auth.AccessSecret), rest.WithPrefix("/api"))
	// 跨端共享 logo 配置：运行时从可配置 URL 拉取增量包并与内置包合并下发；
	// 拉取失败回退内置包，未配置 LOGO_SHARE_URL 时功能关闭。
	logoShare := logoshare.New(os.Getenv("LOGO_SHARE_URL"))
	if logoShare.Enabled() {
		go func() {
			if err := logoShare.Refresh(context.Background()); err != nil {
				logx.Errorf("logo share 拉取失败: %v", err)
			}
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for range ticker.C {
				if err := logoShare.Refresh(context.Background()); err != nil {
					logx.Errorf("logo share 拉取失败: %v", err)
				}
			}
		}()
	}
	RegisterHandlers(server, logoShare)
	// MCP 服务：端点常驻注册，开关与密钥运行时读取（热生效，无需重启），
	// 可在 Web/App 设置里修改并持久化到 /data/config/mcp-config.json。
	// 环境变量 MCP_ENABLED / MCP_ACCESS_KEY 仅作为首次启动的初始值。
	mcpManager := mcp.NewManager(
		filepath.Join(ctx.Config.ReleaseWatchDataDir(), "mcp-config.json"),
		os.Getenv(config.EnvMCPEnabled),
		os.Getenv(config.MCPAccessKeyEnvName()),
	)
	server.AddRoute(rest.Route{
		Method:  http.MethodPost,
		Path:    "/mcp",
		Handler: mcp.NewHandler(ctx, mcpManager, config.Version).ServeHTTP,
	})
	configAPI := mcp.NewConfigAPI(mcpManager)
	server.AddRoutes([]rest.Route{
		{
			Method:  http.MethodGet,
			Path:    "/mcp/config",
			Handler: configAPI.GetHandler(),
		},
		{
			Method:  http.MethodPost,
			Path:    "/mcp/config",
			Handler: configAPI.UpdateHandler(),
		},
	}, rest.WithJwt(ctx.Config.Auth.AccessSecret), rest.WithPrefix("/api"))
	if mcpManager.Enabled() {
		logx.Info("MCP 服务已启用: POST /mcp（配置接口 GET/POST /api/mcp/config）")
	} else {
		logx.Info("MCP 服务未启用，可在 Web/App 设置中开启")
	}
	fmt.Printf("Starting server at %s:%d...\n", c.Host, c.Port)
	logx.Info("程序版本" + config.Version)
	server.Start()
}

// serveFrontIndex 将内嵌的 index.html 以 SPA 深链回退方式输出。
func serveFrontIndex(w http.ResponseWriter, r *http.Request, frontFS fs.FS) {
	index, err := fs.ReadFile(frontFS, "index.html")
	if err != nil {
		http.Error(w, "front index unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(index)
}

func RegisterHandlers(engine *rest.Server, logoShare *logoshare.Service) {
	frontFS, err := fs.Sub(embeddedFront, "front")
	if err != nil {
		log.Fatal(err)
	}

	frontFileServer := http.StripPrefix("/manager", http.FileServer(http.FS(frontFS)))

	assetsHandler := http.FileServer(http.FS(frontFS))

	// Serve custom icons
	iconFileServer := http.StripPrefix("/src/config/image/", http.FileServer(http.Dir("/data/config/image")))
	engine.AddRoutes(
		[]rest.Route{
			{
				Method: http.MethodGet,
				Path:   "/src/config/image/:file",
				Handler: func(w http.ResponseWriter, r *http.Request) {
					iconFileServer.ServeHTTP(w, r)
				},
			},
		},
	)

	engine.AddRoutes(
		[]rest.Route{
			{
				Method: http.MethodGet,
				Path:   "/manager",
				// 入口页禁缓存：升级后浏览器不得停留在旧版 UI（带 hash 的资源名可长期缓存）
				Handler: func(w http.ResponseWriter, r *http.Request) {
					serveFrontIndex(w, r, frontFS)
				},
			},
			{
				Method: http.MethodGet,
				Path:   "/manager/share-logos.json",
				// 合并视图：内置包 + 远程增量包（LOGO_SHARE_URL 拉取）。
				Handler: func(w http.ResponseWriter, r *http.Request) {
					embedBytes, err := fs.ReadFile(frontFS, "share-logos.json")
					if err != nil {
						http.Error(w, "share pack unavailable", http.StatusNotFound)
						return
					}
					var embed logoshare.Pack
					_ = json.Unmarshal(embedBytes, &embed)
					mappings, mono, version := logoShare.Merged(embed.Mappings, embed.Mono, logoShare.IconBase())
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.Header().Set("Cache-Control", "no-cache")
					_ = json.NewEncoder(w).Encode(map[string]interface{}{
						"version":  version,
						"mappings": mappings,
						"mono":     mono,
					})
				},
			},
			{
				Method: http.MethodGet,
				Path:   "/manager/share-icon/:file",
				// 远程增量包的图标直接 302 到远程源（如 CDN）；内置包走本地文件。
				Handler: func(w http.ResponseWriter, r *http.Request) {
					if logoShare.IconBase() != "" {
						file := pathvar.Vars(r)["file"]
						if file != "" && !strings.Contains(file, "/") && strings.Contains(file, ".") {
							http.Redirect(w, r, logoShare.IconBase()+logoshare.IconPrefix+file, http.StatusFound)
							return
						}
					}
					frontFileServer.ServeHTTP(w, r)
				},
			},
			{
				Method: http.MethodGet,
				Path:   "/manager/:path",
				// SPA 深链回退：/manager/compose 这类无后缀路径不存在对应文件时，
				// 回退 index.html 让前端接管路由；带后缀的资源仍按文件处理（缺失返回 404）。
				Handler: func(w http.ResponseWriter, r *http.Request) {
					if !strings.Contains(r.URL.Path, ".") {
						serveFrontIndex(w, r, frontFS)
						return
					}
					frontFileServer.ServeHTTP(w, r)
				},
			},
			{
				Method: http.MethodGet,
				Path:   "/manager/assets/:path",
				Handler: func(w http.ResponseWriter, r *http.Request) {
					frontFileServer.ServeHTTP(w, r)
				},
			},
			{
				Method: http.MethodGet,
				Path:   "/assets/:path",
				Handler: func(w http.ResponseWriter, r *http.Request) {
					assetsHandler.ServeHTTP(w, r)
				},
			},
		},
	)
}

// 检查并创建日志目录
func ensureLogDirectory(logDir string) error {
	if _, err := os.Stat(logDir); os.IsNotExist(err) {
		return os.MkdirAll(logDir, 0755) // 创建目录并设置权限
	}
	return nil
}

// SetupLog 初始化日志设置
func SetupLog(logDir string) error {
	// 检查日志目录是否存在
	if err := ensureLogDirectory(logDir); err != nil {
		return fmt.Errorf("failed to create log directory: %v", err)
	}

	logConf := logx.LogConf{
		Path:     logDir,
		Level:    "info",
		KeepDays: 7,
		Compress: true,
		Mode:     "file",
	}
	logx.MustSetup(logConf)
	logx.AddWriter(logx.NewWriter(os.Stdout))
	return nil
}
