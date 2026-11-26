//go:build docker

package composefile

import (
	"context"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"
)

// 端到端验证采纳切换：真实创建容器、改名备份、按原配置重建并确认运行。
// 需要本地 Docker；CI 默认不跑（-tags docker 手工执行）。
func TestAdoptIntegration(t *testing.T) {
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Skipf("无法连接 Docker: %v", err)
	}
	ctx := context.Background()
	if _, err := cli.Ping(ctx); err != nil {
		t.Skipf("Docker 不可用: %v", err)
	}

	const srcName = "dc-adopt-it-source"
	_ = cli.ContainerRemove(ctx, srcName, container.RemoveOptions{Force: true})
	t.Cleanup(func() {
		_ = cli.ContainerRemove(ctx, srcName, container.RemoveOptions{Force: true})
		rows, _ := cli.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(
			filters.Arg("label", "com.docker.compose.project=dc-adopt-it"))})
		for _, row := range rows {
			_ = cli.ContainerRemove(ctx, row.ID, container.RemoveOptions{Force: true})
		}
	})

	// 起一个带端口/环境变量/自定义网络的源容器
	if _, err := cli.NetworkCreate(ctx, "dc-adopt-it-net", network.CreateOptions{}); err != nil &&
		!strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	tmpDir := t.TempDir()
	created, err := cli.ContainerCreate(ctx, &container.Config{
		Image: "alpine:3.20",
		Cmd:   []string{"sleep", "3600"},
		Env:   []string{"APP_MODE=test"},
		ExposedPorts: nat.PortSet{
			"6379/tcp": struct{}{},
		},
		Labels: map[string]string{"purpose": "adopt-it"},
	}, &container.HostConfig{
		PortBindings: nat.PortMap{"6379/tcp": []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: "16399"}}},
		RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
		Binds:         []string{tmpDir + ":/data"},
	}, &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
		"dc-adopt-it-net": {},
	}}, nil, srcName)
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}

	// 预览：生成配置且敏感值不落明文
	preview, err := PreviewAdoption(ctx, cli, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	preview.Filename = "dc-adopt-it.yml"
	preview.ProjectName = "dc-adopt-it"
	preview.ServiceName = "source"
	if !strings.Contains(preview.Content, "container_name: "+srcName) {
		t.Fatalf("预览未包含容器名:\n%s", preview.Content)
	}
	if strings.Contains(preview.Content, "APP_MODE=test") {
		t.Fatalf("环境变量明文不应出现在配置中:\n%s", preview.Content)
	}

	// 写入配置（与 API 路径一致：引用键由服务端内存中的原值提供）
	store := NewStore(tmpDir)
	if err := store.SaveAdoptionFile(preview.Filename, preview.Content, preview.EnvValues()); err != nil {
		t.Fatalf("配置校验失败: %v", err)
	}

	exec := NewExecutor(store.Dir()).WithDockerClient(cli)
	outcome, err := exec.AdoptContainer(ctx, preview, preview.Filename, nil)
	if err != nil {
		t.Fatalf("采纳失败: %v（rollback=%v）", err, outcome != nil && outcome.RolledBack)
	}
	if outcome.RolledBack {
		t.Fatal("成功路径不应触发回滚")
	}

	// 新容器应带 compose 标签且在运行
	rows, err := cli.ContainerList(ctx, container.ListOptions{Filters: filters.NewArgs(
		filters.Arg("label", "com.docker.compose.project=dc-adopt-it"))})
	if err != nil || len(rows) != 1 {
		t.Fatalf("应存在 1 个采纳容器, got %d, err=%v", len(rows), err)
	}
	if rows[0].Labels[labelConfigFiles] != exec.composeFilePath(preview.Filename) {
		t.Fatalf("config_files 标签不匹配: %s", rows[0].Labels[labelConfigFiles])
	}
	if rows[0].State != "running" {
		t.Fatalf("新容器未运行: %s", rows[0].State)
	}
	// 备份容器存在且已停止
	backup, err := cli.ContainerInspect(ctx, outcome.BackupContainer)
	if err != nil {
		t.Fatalf("备份容器不存在: %v", err)
	}
	if backup.State.Running {
		t.Fatal("备份容器应处于停止状态")
	}
	// 环境变量与端口保留
	if !containsString(backup.Config.Env, "APP_MODE=test") {
		t.Fatal("备份容器应保留原环境变量")
	}
	newEnv := rows[0].Labels
	_ = newEnv
	detail, err := cli.ContainerInspect(ctx, rows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(detail.Config.Env, "APP_MODE=test") {
		t.Fatal("新容器应保留环境变量")
	}
	if len(detail.HostConfig.PortBindings["6379/tcp"]) == 0 {
		t.Fatal("新容器应保留端口映射")
	}
}

// 失败回滚路径说明：AdoptContainer 的回滚依赖「新容器启动后退出」，无法在不
// 干扰真实端口的前提下稳定构造（原容器与新容器端口相同）。回滚的构成步骤
// （remove 新容器 → rename 备份 → start 原容器）与 updatecontainer 的
// failWithRestore 同构并有单测覆盖；成功路径已由 TestAdoptIntegration 端到端验证。

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}
