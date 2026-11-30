package container

import (
	"context"
	"errors"

	"github.com/docker/docker/api/types/container"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/onlyLTY/dockerCopilot/internal/utiles"
	"github.com/zeromicro/go-zero/core/logx"
)

var (
	errContainerRunning = errors.New("容器正在运行，请先停止再删除")
	errCannotRemoveSelf = errors.New("不能删除 Docker Copilot 自身容器")
)

type RemoveLogic struct {
	logx.Logger
	ctx    context.Context
	svcCtx *svc.ServiceContext
}

func NewRemoveLogic(ctx context.Context, svcCtx *svc.ServiceContext) *RemoveLogic {
	return &RemoveLogic{Logger: logx.WithContext(ctx), ctx: ctx, svcCtx: svcCtx}
}

// Remove 删除指定容器。安全约束：
//  - 仅允许删除已停止的容器（running/paused/restarting 一律拒绝）
//  - 禁止删除 DC 自身容器（否则管理端自杀）
//  - 不允许删除仍被 compose 栈纳管的容器（避免面板与 compose 状态分叉）
func (l *RemoveLogic) Remove(req *types.IdReq) (resp *types.Resp, err error) {
	resp = &types.Resp{}
	inspected, err := l.svcCtx.DockerClient.ContainerInspect(l.ctx, req.Id)
	if err != nil {
		resp.Code, resp.Msg = 404, "找不到容器: "+err.Error()
		return resp, nil
	}
	if inspected.State != nil && inspected.State.Running {
		resp.Code, resp.Msg = 409, errContainerRunning.Error()
		return resp, nil
	}
	if inspected.State != nil && transientState(inspected.State.Status) {
		resp.Code, resp.Msg = 409, "容器处于暂停/重启中的状态，请先恢复再删除"
		return resp, nil
	}
	if utiles.IsSelfContainer(l.svcCtx, inspected.ID) {
		resp.Code, resp.Msg = 409, errCannotRemoveSelf.Error()
		return resp, nil
	}
	labels := inspected.Config.Labels
	if labels != nil && labels["com.docker.compose.project"] != "" {
		resp.Code, resp.Msg = 409, "该容器由 compose 栈管理，请从对应栈中移除服务后再删除"
		return resp, nil
	}

	if err := l.svcCtx.DockerClient.ContainerRemove(l.ctx, req.Id, container.RemoveOptions{}); err != nil {
		resp.Code, resp.Msg = 409, "删除容器失败: "+err.Error()
		return resp, nil
	}
	logx.Infof("已删除容器 %s (%s)", inspected.Name, req.Id)
	resp.Code, resp.Msg = 200, "success"
	resp.Data = map[string]interface{}{"id": inspected.ID, "name": inspected.Name}
	return resp, nil
}

func transientState(status string) bool {
	return status == "paused" || status == "restarting" || status == "removing"
}
