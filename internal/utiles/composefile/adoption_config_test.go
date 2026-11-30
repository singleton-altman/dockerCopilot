package composefile

import (
	"strings"
	"testing"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/go-connections/nat"
)

func adoptionFixture() (types.ContainerJSON, *container.Config) {
	imageDefaults := &container.Config{
		Env:        []string{"PATH=/usr/bin", "TZ=Asia/Shanghai"},
		Entrypoint: []string{"/entry.sh"},
		Labels:     map[string]string{"maintainer": "x"},
	}
	source := types.ContainerJSON{
		ContainerJSONBase: &types.ContainerJSONBase{
			ID:    "abc123def456789",
			Name:  "/my-app",
			Image: "sha256:1234567890abcdef",
			State: &types.ContainerState{Status: "running", Running: true},
			HostConfig: &container.HostConfig{
				RestartPolicy: container.RestartPolicy{Name: "unless-stopped"},
				PortBindings: nat.PortMap{
					"8080/tcp": []nat.PortBinding{{HostIP: "127.0.0.1", HostPort: "13003"}},
				},
				NetworkMode: "appnet",
			},
		},
		Config: &container.Config{
			Image:      "example/app:1.2.3",
			Hostname:   "abc123def456",
			Env:        []string{"PATH=/usr/bin", "TZ=Asia/Shanghai", "SECRET_TOKEN=s3cr3t"},
			Entrypoint: []string{"/entry.sh", "--serve"},
			Labels:     map[string]string{"maintainer": "x", "custom": "v1"},
			ExposedPorts: nat.PortSet{
				"8080/tcp": struct{}{},
			},
		},
		NetworkSettings: &types.NetworkSettings{
			Networks: map[string]*network.EndpointSettings{
				"appnet": {Aliases: []string{"my-app"}},
			},
		},
		Mounts: []types.MountPoint{
			{Type: "bind", Source: "/data/app", Destination: "/app/data", RW: true},
			{Type: "bind", Source: "/etc/app", Destination: "/etc/app", RW: false},
			{Type: "volume", Name: "app-cache", Destination: "/cache", RW: true},
		},
	}
	return source, imageDefaults
}

func TestBuildAdoptionPreviewBasic(t *testing.T) {
	source, defaults := adoptionFixture()
	plan, err := buildAdoptionPreview(source, defaults)
	if err != nil {
		t.Fatal(err)
	}
	if plan.ServiceName != "my-app" {
		t.Fatalf("服务名: %s", plan.ServiceName)
	}
	if !strings.HasPrefix(plan.ProjectName, "dc-my-app-") {
		t.Fatalf("项目名应包含原容器 ID 前缀: %s", plan.ProjectName)
	}
	content := plan.Content
	for _, want := range []string{
		"image: example/app:1.2.3",
		"container_name: my-app",
		"restart: unless-stopped",
		"published: \"13003\"",
		"host_ip: 127.0.0.1",
		"target: 8080",
		"source: /data/app",
		"read_only: true",
		"external: true",
		"name: appnet",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("配置缺少 %q:\n%s", want, content)
		}
	}
	// 与镜像默认值相同的变量不写入；不同的变量写成引用
	if strings.Contains(content, "PATH") || strings.Contains(content, "TZ") {
		t.Fatalf("与镜像默认值相同的环境变量不应写入:\n%s", content)
	}
	if !strings.Contains(content, "SECRET_TOKEN") {
		t.Fatalf("覆盖的变量应写为引用:\n%s", content)
	}
	if strings.Contains(content, "s3cr3t") {
		t.Fatalf("敏感值不得以明文出现在配置中:\n%s", content)
	}
	// entrypoint 与镜像不同 → 整体写成引用
	if !strings.Contains(content, "entrypoint") {
		t.Fatalf("自定义 entrypoint 应保留:\n%s", content)
	}
	if len(plan.RequiredEnv) == 0 {
		t.Fatal("应列出必需变量")
	}
}

func TestBuildAdoptionPreviewRejectsComposeManaged(t *testing.T) {
	source, defaults := adoptionFixture()
	source.Config.Labels[labelProject] = "other"
	if _, err := buildAdoptionPreview(source, defaults); err != nil {
		// buildAdoptionPreview 本身不校验；由 PreviewAdoption 的 checkAdoptionTarget 负责
		t.Logf("unexpected: %v", err)
	}
	if err := checkAdoptionTarget(source); err == nil {
		t.Fatal("compose 纳管容器应被拒绝")
	}
}

func TestCheckAdoptionTargetRejectsAutoRemove(t *testing.T) {
	source, _ := adoptionFixture()
	source.HostConfig.AutoRemove = true
	if err := checkAdoptionTarget(source); err == nil {
		t.Fatal("AutoRemove 容器应被拒绝")
	}
}

func TestCheckAdoptionTargetAcceptsStopped(t *testing.T) {
	source, _ := adoptionFixture()
	source.State = &types.ContainerState{Status: "exited", Running: false}
	if err := checkAdoptionTarget(source); err != nil {
		t.Fatalf("已停止容器应可采纳: %v", err)
	}
}

func TestBuildAdoptionPreviewHostNetwork(t *testing.T) {
	source, defaults := adoptionFixture()
	source.HostConfig.NetworkMode = "host"
	source.HostConfig.PortBindings = nil
	plan, err := buildAdoptionPreview(source, defaults)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Content, `network_mode: host`) {
		t.Fatalf("host 网络应写 network_mode:\n%s", plan.Content)
	}
	if strings.Contains(plan.Content, "published:") {
		t.Fatalf("host 网络下不应写端口映射:\n%s", plan.Content)
	}
}
