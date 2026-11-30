package image

import (
	"context"

	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/onlyLTY/dockerCopilot/internal/utiles"
	"github.com/zeromicro/go-zero/core/logx"
)

type PruneLogic struct {
	logx.Logger
	ctx    context.Context
	svcCtx *svc.ServiceContext
}

func NewPruneLogic(ctx context.Context, svcCtx *svc.ServiceContext) *PruneLogic {
	return &PruneLogic{Logger: logx.WithContext(ctx), ctx: ctx, svcCtx: svcCtx}
}

// Prune 批量清理未使用镜像：
//  - 先列出将删除的镜像（dryRun=true 到此为止，返回清单供用户确认）
//  - dryRun=false 时按 ID 逐个删除，返回成功项与失败详情
func (l *PruneLogic) Prune(req *types.PruneImagesReq) (resp *types.Resp, err error) {
	resp = &types.Resp{}
	candidates, err := utiles.ListPrunableImages(l.svcCtx, req.DanglingOnly)
	if err != nil {
		resp.Code, resp.Msg = 500, err.Error()
		resp.Data = map[string]interface{}{}
		return resp, nil
	}
	if req.DryRun {
		resp.Code, resp.Msg = 200, "dry-run"
		resp.Data = map[string]interface{}{
			"candidates": candidates,
			"count":      len(candidates),
			"dryRun":     true,
		}
		return resp, nil
	}
	ids := make([]string, 0, len(candidates))
	for _, c := range candidates {
		ids = append(ids, c.ID)
	}
	removed, failures := utiles.RemoveImagesByIDs(l.svcCtx, ids)
	resp.Code = 200
	if len(failures) > 0 {
		resp.Msg = "部分镜像清理失败"
	} else {
		resp.Msg = "success"
	}
	resp.Data = map[string]interface{}{
		"removed":  removed,
		"failures": failures,
		"count":    len(removed),
	}
	return resp, nil
}
