package composefile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"gopkg.in/yaml.v3"
)

// labelProject 是 compose 项目标签，用于识别容器归属。
const labelProject = "com.docker.compose.project"

// AdoptionPreview describes a standalone container as a Compose service.
// Container-specific environment, command and label values are references.
// envValues maps the generated ${DC_ADOPT_...} keys to the original values;
// it stays server-side (json:"-") so secrets never round-trip through clients.
type AdoptionPreview struct {
	Filename    string   `json:"filename"`
	ServiceName string   `json:"serviceName"`
	ProjectName string   `json:"projectName"`
	Content     string   `json:"content"`
	RequiredEnv []string `json:"requiredEnv,omitempty"`
	Warnings    []string `json:"warnings"`

	source    types.ContainerJSON
	envValues map[string]string
}

// EnvValues 返回引用键 → 原值的映射（服务端内部使用，不进入 JSON）。
func (p *AdoptionPreview) EnvValues() map[string]string {
	if p == nil {
		return nil
	}
	out := make(map[string]string, len(p.envValues))
	for key, value := range p.envValues {
		out[key] = value
	}
	return out
}

// SourceID 返回被采纳的原容器 ID。
func (p *AdoptionPreview) SourceID() string {
	if p == nil {
		return ""
	}
	return p.source.ID
}

// BackupName 返回切换时原容器的备份名（项目名-服务名-bak-时间戳）。
func (p *AdoptionPreview) BackupName() string {
	return sanitizedComposeName(p.ProjectName + "-" + p.ServiceName + "-bak-" + time.Now().Format("20060102-150405"))
}

// sanitizedComposeName 把任意字符串过滤为 compose 项目/服务/容器名允许的字符集
// （小写字母、数字、下划线、短横线），返回全新字符串。
func sanitizedComposeName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-_")
	if len(out) > 100 {
		out = out[:100]
	}
	return out
}

// isSafeComposeName 判断名称是否已完全符合白名单字符集（未发生任何过滤）。
func isSafeComposeName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "-") && sanitizedComposeName(name) == name
}

// PreviewAdoption 读取容器与其本地镜像配置，生成可审阅的 Compose 服务定义。
// 只读：不写盘、不动容器。
func PreviewAdoption(ctx context.Context, docker *client.Client, id string) (*AdoptionPreview, error) {
	if docker == nil {
		return nil, errors.New("Docker 客户端不可用")
	}
	source, err := docker.ContainerInspect(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("读取原容器失败: %w", err)
	}
	if err := checkAdoptionTarget(source); err != nil {
		return nil, err
	}
	img, _, err := docker.ImageInspectWithRaw(ctx, source.Image)
	if err != nil || img.Config == nil {
		return nil, errors.New("无法读取原容器的本地镜像配置")
	}
	return buildAdoptionPreview(source, img.Config)
}

func checkAdoptionTarget(source types.ContainerJSON) error {
	if source.ContainerJSONBase == nil || source.ID == "" || source.Name == "" ||
		source.Config == nil || source.HostConfig == nil || source.State == nil {
		return errors.New("原容器的配置或状态不完整")
	}
	if hostname, err := os.Hostname(); err == nil && hostname != "" {
		_, inDocker := os.Stat("/.dockerenv")
		if source.ID == hostname || (len(hostname) == 12 && strings.HasPrefix(source.ID, hostname)) ||
			(inDocker == nil && source.Config.Hostname == hostname) {
			return errors.New("不能采纳 Docker Copilot 自身容器")
		}
	}
	if source.Config.Labels[labelProject] != "" || source.Config.Labels["com.docker.swarm.service.id"] != "" {
		return errors.New("仅支持采纳独立容器，请在原项目管理器中操作此容器")
	}
	if source.HostConfig.AutoRemove {
		return errors.New("无法采纳退出后自动删除的容器")
	}
	switch source.State.Status {
	case "created", "exited", "running":
		return nil
	default:
		return errors.New("仅支持采纳运行中或已停止的容器")
	}
}

func buildAdoptionPreview(source types.ContainerJSON, defaults *container.Config) (*AdoptionPreview, error) {
	name := strings.TrimPrefix(source.Name, "/")
	serviceName := normalizedServiceName(name)
	// Include the original ID so unrelated files can never share a default project.
	projectName := "dc-" + serviceName + "-" + source.ID[:min(12, len(source.ID))]
	preview := &AdoptionPreview{
		Filename:    serviceName + ".yml",
		ServiceName: serviceName,
		ProjectName: projectName,
		Warnings:    []string{"采纳复用已有挂载，容器可写层中的文件不会迁移。"},
		source:      source,
		envValues:   map[string]string{},
	}
	cfg := source.Config
	if cfg.Image == "" || source.Image == "" {
		return nil, errors.New("原容器缺少镜像引用")
	}
	service := map[string]any{
		"image":          composeLiteral(cfg.Image),
		"container_name": name,
	}
	project := map[string]any{"name": projectName, "services": map[string]any{serviceName: service}}
	reference := func(key, value string) string {
		if value == "" {
			return ""
		}
		key = "DC_ADOPT_" + strings.ToUpper(strings.ReplaceAll(projectName, "-", "_")) + "_" + key
		preview.RequiredEnv = append(preview.RequiredEnv, key)
		preview.envValues[key] = value
		return "${" + key + "?}"
	}

	if err := adoptionEnvironment(service, cfg, defaults, reference); err != nil {
		return nil, err
	}
	for key, argv := range map[string]struct{ actual, image []string }{
		"entrypoint": {cfg.Entrypoint, defaults.Entrypoint},
		"command":    {cfg.Cmd, defaults.Cmd},
	} {
		if !slices.Equal(argv.actual, argv.image) {
			service[key] = referencedArgs(argv.actual, strings.ToUpper(key), reference)
		}
	}
	labels := map[string]string{}
	for i, key := range slices.Sorted(maps.Keys(cfg.Labels)) {
		if original, ok := defaults.Labels[key]; !ok || original != cfg.Labels[key] {
			labels[key] = reference("LABEL_"+strconv.Itoa(i+1), cfg.Labels[key])
		}
	}
	if len(labels) > 0 {
		service["labels"] = labels
	}
	adoptionContainerOptions(service, source, defaults, reference)
	if err := adoptionConnections(project, service, source); err != nil {
		return nil, err
	}
	if len(preview.RequiredEnv) > 0 {
		slices.Sort(preview.RequiredEnv)
		preview.Warnings = append(preview.Warnings, "切换前请在 Compose 环境中设置 requiredEnv 列出的变量，值须与原容器一致。")
	}
	content, err := yaml.Marshal(project)
	if err != nil {
		return nil, fmt.Errorf("生成 Compose YAML 失败: %w", err)
	}
	preview.Content = string(content)
	return preview, nil
}

func adoptionEnvironment(service map[string]any, cfg, defaults *container.Config, reference func(string, string) string) error {
	vars, imageVars := envValues(cfg.Env), envValues(defaults.Env)
	if len(vars) != len(cfg.Env) {
		return errors.New("原容器存在重复或无效的环境变量，无法安全采纳")
	}
	overrides := map[string]string{}
	for key, value := range vars {
		if imageValue, ok := imageVars[key]; ok && imageValue == value {
			continue
		}
		if !isValidEnvKey(key) {
			return fmt.Errorf("环境变量名 %q 无法用 Compose 变量引用", key)
		}
		overrides[key] = reference("ENV_"+key, value)
	}
	if len(overrides) > 0 {
		service["environment"] = overrides
	}
	return nil
}

func envValues(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok && key != "" {
			values[key] = value
		}
	}
	return values
}

func referencedArgs(argv []string, prefix string, reference func(string, string) string) []string {
	out := make([]string, len(argv))
	for i, arg := range argv {
		out[i] = reference(prefix+"_"+strconv.Itoa(i+1), arg)
	}
	return out
}

func adoptionContainerOptions(service map[string]any, source types.ContainerJSON, defaults *container.Config, reference func(string, string) string) {
	cfg, host := source.Config, source.HostConfig
	if hostname := adoptedHostname(source); hostname != "" {
		service["hostname"] = composeLiteral(hostname)
	}
	for k, v := range map[string]string{"domainname": cfg.Domainname, "user": cfg.User, "working_dir": cfg.WorkingDir, "stop_signal": cfg.StopSignal} {
		if v != "" {
			service[k] = composeLiteral(v)
		}
	}
	for k, v := range map[string]bool{"tty": cfg.Tty, "stdin_open": cfg.OpenStdin, "privileged": host.Privileged, "read_only": host.ReadonlyRootfs} {
		if v {
			service[k] = true
		}
	}
	if cfg.StopTimeout != nil {
		service["stop_grace_period"] = strconv.Itoa(*cfg.StopTimeout) + "s"
	}
	if host.Init != nil {
		service["init"] = *host.Init
	}
	if restart := string(host.RestartPolicy.Name); restart != "" {
		if restart == "on-failure" && host.RestartPolicy.MaximumRetryCount != 0 {
			restart += ":" + strconv.Itoa(host.RestartPolicy.MaximumRetryCount)
		}
		service["restart"] = restart
	}
	for k, v := range map[string][]string{
		"cap_add": host.CapAdd, "cap_drop": host.CapDrop, "dns": host.DNS, "dns_opt": host.DNSOptions,
		"dns_search": host.DNSSearch, "extra_hosts": host.ExtraHosts, "group_add": host.GroupAdd,
	} {
		if len(v) > 0 {
			values := make([]string, len(v))
			for i, value := range v {
				values[i] = composeLiteral(value)
			}
			service[k] = values
		}
	}
	if host.LogConfig.Type != "" {
		logging := map[string]any{"driver": host.LogConfig.Type}
		if len(host.LogConfig.Config) > 0 {
			options := map[string]string{}
			for i, k := range slices.Sorted(maps.Keys(host.LogConfig.Config)) {
				options[k] = reference("LOG_"+strconv.Itoa(i+1), host.LogConfig.Config[k])
			}
			logging["options"] = options
		}
		service["logging"] = logging
	}
	if health := cfg.Healthcheck; health != nil && !reflect.DeepEqual(health, defaults.Healthcheck) {
		test := []string{}
		if len(health.Test) > 0 {
			test = append(test, health.Test[0])
			test = append(test, referencedArgs(health.Test[1:], "HEALTHCHECK", reference)...)
		}
		service["healthcheck"] = map[string]any{
			"test": test, "interval": health.Interval.String(), "timeout": health.Timeout.String(),
			"start_period": health.StartPeriod.String(), "start_interval": health.StartInterval.String(), "retries": health.Retries,
		}
	}
}

func adoptedHostname(source types.ContainerJSON) string {
	if source.Config.Hostname == source.ID[:min(len(source.ID), 12)] {
		return ""
	}
	return source.Config.Hostname
}

func adoptionConnections(project, service map[string]any, source types.ContainerJSON) error {
	host := source.HostConfig
	if host.PublishAllPorts || host.NetworkMode.IsContainer() || len(host.VolumesFrom) > 0 || len(host.Links) > 0 {
		return errors.New("采纳暂不支持自动发布端口、共享容器网络、volumes-from 或旧式 links")
	}
	if len(source.Config.ExposedPorts) > 0 {
		service["expose"] = slices.Sorted(maps.Keys(source.Config.ExposedPorts))
	}
	if len(host.PortBindings) > 0 {
		ports := make([]map[string]any, 0, len(host.PortBindings))
		for _, port := range slices.Sorted(maps.Keys(host.PortBindings)) {
			for _, binding := range host.PortBindings[port] {
				if binding.HostPort == "" || binding.HostPort == "0" {
					return errors.New("请为随机发布的端口指定固定的宿主机端口后再采纳")
				}
				mapping := map[string]any{"target": port.Int(), "published": binding.HostPort, "protocol": port.Proto()}
				if binding.HostIP != "" {
					mapping["host_ip"] = binding.HostIP
				}
				ports = append(ports, mapping)
			}
		}
		if len(ports) > 0 {
			service["ports"] = ports
		}
	}
	if err := adoptionNetworks(project, service, source); err != nil {
		return err
	}
	return adoptionMounts(project, service, source)
}

func adoptionNetworks(project, service map[string]any, source types.ContainerJSON) error {
	if source.NetworkSettings == nil {
		return errors.New("原容器的网络配置不完整")
	}
	mode := string(source.HostConfig.NetworkMode)
	networks := source.NetworkSettings.Networks
	switch mode {
	case "host", "none":
		service["network_mode"] = mode
		return nil
	case "", "default", "bridge":
		if len(networks) == 0 || (len(networks) == 1 && networks["bridge"] != nil) {
			service["network_mode"] = "bridge"
			return nil
		}
	}
	if len(networks) == 0 {
		return errors.New("无法确认原容器连接的网络")
	}
	definitions, connected := map[string]any{}, map[string]any{}
	for i, name := range slices.Sorted(maps.Keys(networks)) {
		endpoint := networks[name]
		if endpoint == nil || endpoint.IPAMConfig != nil || len(endpoint.Links) > 0 || len(endpoint.DriverOpts) > 0 || name == "bridge" {
			return errors.New("采纳暂不支持静态地址、网络 links、驱动选项或混合默认 bridge 网络")
		}
		alias := "net-" + strconv.Itoa(i+1)
		definitions[alias] = map[string]any{"external": true, "name": composeLiteral(name)}
		attach := map[string]any{}
		if len(endpoint.Aliases) > 0 {
			attach["aliases"] = endpoint.Aliases
		}
		if name == mode {
			attach["priority"] = 100
		}
		connected[alias] = attach
	}
	project["networks"], service["networks"] = definitions, connected
	return nil
}

func adoptionMounts(project, service map[string]any, source types.ContainerJSON) error {
	if len(source.HostConfig.Mounts) != 0 || len(source.HostConfig.Tmpfs) != 0 {
		return errors.New("采纳暂不支持带高级挂载选项的 --mount 或 tmpfs")
	}
	volumes := map[string]any{}
	mounts := make([]map[string]any, 0, len(source.Mounts))
	for _, m := range source.Mounts {
		item := map[string]any{"type": string(m.Type), "target": composeLiteral(m.Destination), "read_only": !m.RW}
		switch m.Type {
		case "bind":
			if !path.IsAbs(m.Source) {
				return errors.New("采纳要求绑定挂载使用宿主机绝对路径")
			}
			item["source"] = composeLiteral(m.Source)
			bind := map[string]any{"create_host_path": false}
			if m.Propagation != "" {
				bind["propagation"] = string(m.Propagation)
			}
			for _, flag := range strings.Split(m.Mode, ",") {
				switch flag {
				case "", "rw", "ro", string(m.Propagation):
				case "z", "Z":
					bind["selinux"] = flag
				default:
					return errors.New("绑定挂载带有无法转换的选项")
				}
			}
			item["bind"] = bind
		case "volume":
			if m.Name == "" {
				return errors.New("无法识别原容器的数据卷")
			}
			alias := "volume-" + strconv.Itoa(len(mounts)+1)
			volumes[alias] = map[string]any{"external": true, "name": composeLiteral(m.Name)}
			item["source"] = alias
			item["volume"] = map[string]any{"nocopy": true}
		default:
			return fmt.Errorf("采纳暂不支持 %s 类型的挂载", m.Type)
		}
		mounts = append(mounts, item)
	}
	if len(mounts) > 0 {
		service["volumes"] = mounts
	}
	if len(volumes) > 0 {
		project["volumes"] = volumes
	}
	return nil
}

func normalizedServiceName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(name))
	name = strings.Trim(name, "_-")
	if name == "" {
		return "service"
	}
	return name[:min(64, len(name))]
}

func composeLiteral(value string) string {
	return strings.ReplaceAll(value, "$", "$$")
}
