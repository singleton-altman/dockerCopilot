package network

import (
	"context"

	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/onlyLTY/dockerCopilot/internal/utiles"
	"github.com/zeromicro/go-zero/core/logx"
)

type Logic struct {
	logx.Logger
	ctx    context.Context
	svcCtx *svc.ServiceContext
}

func NewLogic(ctx context.Context, svcCtx *svc.ServiceContext) *Logic {
	return &Logic{Logger: logx.WithContext(ctx), ctx: ctx, svcCtx: svcCtx}
}

// List 返回当前未被任何容器使用的网络。
func (l *Logic) List() (resp *types.Resp, err error) {
	resp = &types.Resp{}
	items, err := utiles.ListOrphanNetworks(l.svcCtx)
	if err != nil {
		resp.Code, resp.Msg = 500, err.Error()
		resp.Data = []utiles.OrphanNetwork{}
		return resp, nil
	}
	resp.Code, resp.Msg = 200, "success"
	resp.Data = map[string]interface{}{"networks": items}
	return resp, nil
}

// Clean 删除请求中指定的孤儿网络（再次逐个确认无容器连接）。
func (l *Logic) Clean(req *types.CleanNetworksReq) (resp *types.Resp, err error) {
	resp = &types.Resp{}
	if len(req.IDs) == 0 {
		resp.Code, resp.Msg = 400, "请提供要清理的网络 ID"
		resp.Data = map[string]interface{}{}
		return resp, nil
	}
	removed, failures := utiles.RemoveOrphanNetworks(l.svcCtx, req.IDs)
	resp.Code = 200
	if len(failures) > 0 {
		resp.Msg = "部分网络清理失败"
	} else {
		resp.Msg = "success"
	}
	resp.Data = map[string]interface{}{"removed": removed, "failures": failures}
	return resp, nil
}
