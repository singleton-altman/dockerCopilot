package utiles

import (
	"context"

	"github.com/docker/docker/api/types/network"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/zeromicro/go-zero/core/logx"
)

// OrphanNetwork 未被任何容器连接的网络。
type OrphanNetwork struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Scope      string   `json:"scope"`
	AttachedTo []string `json:"attachedTo,omitempty"`
}

// ListOrphanNetworks 列出未被任何容器使用的网络。
// 内置 bridge/host/none 是 Docker 默认网络，永不视为孤儿。
func ListOrphanNetworks(ctx *svc.ServiceContext) ([]OrphanNetwork, error) {
	networks, err := ctx.DockerClient.NetworkList(context.Background(), network.ListOptions{})
	if err != nil {
		return nil, err
	}
	result := make([]OrphanNetwork, 0)
	for _, n := range networks {
		if n.Name == "bridge" || n.Name == "host" || n.Name == "none" {
			continue
		}
		if len(n.Containers) > 0 {
			continue
		}
		result = append(result, OrphanNetwork{
			ID:     n.ID,
			Name:   n.Name,
			Driver: n.Driver,
			Scope:  n.Scope,
		})
	}
	return result, nil
}

// RemoveOrphanNetworks 删除指定 ID 列表的网络；每个删除前再次确认仍无容器连接，
// 防止并发部署时误删正在使用的网络。返回成功删除的名称与失败详情。
func RemoveOrphanNetworks(ctx *svc.ServiceContext, ids []string) (removed []string, failures []string) {
	for _, id := range ids {
		n, err := ctx.DockerClient.NetworkInspect(context.Background(), id, network.InspectOptions{})
		if err != nil {
			failures = append(failures, id+": 查询失败: "+err.Error())
			continue
		}
		if len(n.Containers) > 0 {
			failures = append(failures, n.Name+": 仍有容器连接，跳过")
			continue
		}
		if err := ctx.DockerClient.NetworkRemove(context.Background(), id); err != nil {
			failures = append(failures, n.Name+": 删除失败: "+err.Error())
			continue
		}
		logx.Infof("已清理孤儿网络 %s (%s)", n.Name, id[:12])
		removed = append(removed, n.Name)
	}
	return
}
