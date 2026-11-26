package container

import (
	"context"
	"os"

	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/onlyLTY/dockerCopilot/internal/utiles"
	"github.com/zeromicro/go-zero/core/logx"
)

type UpdateLogic struct {
	logx.Logger
	ctx    context.Context
	svcCtx *svc.ServiceContext
}

func NewUpdateLogic(ctx context.Context, svcCtx *svc.ServiceContext) *UpdateLogic {
	return &UpdateLogic{
		Logger: logx.WithContext(ctx),
		ctx:    ctx,
		svcCtx: svcCtx,
	}
}

func (l *UpdateLogic) Update(req *types.ContainerUpdateReq) (resp *types.Resp, err error) {
	resp = &types.Resp{}

	// 先建记录：并发校验与旧容器配置快照都在这里完成，
	// 失败时直接返回给客户端，不产生后台任务。
	rec, err := utiles.BeginUpdate(l.svcCtx, req.Id, req.ContainerName, req.ImageNameAndTag)
	if err != nil {
		resp.Code = 400
		resp.Msg = err.Error()
		resp.Data = map[string]interface{}{}
		return resp, err
	}

	delOldContainer := os.Getenv("DelOldContainer") != "false"
	go func() {
		defer func() {
			if r := recover(); r != nil {
				l.Errorf("Recovered from panic in UpdateContainer: %v", r)
			}
		}()
		// 目标容器是 DC 自身时不能走常规更新：停旧容器会连带杀死更新进程
		//（更新进程就跑在被更新的容器里），NAS 上多次「服务重启，更新未完成」
		// 皆源于此。改走迁移器安全交换，结果以服务重启后的对账为准。
		if utiles.IsSelfContainer(l.svcCtx, rec.OriginalID) {
			l.Infof("检测到自更新目标 %s，改用迁移器安全交换", rec.OriginalID[:12])
			if err := utiles.UpdateSelfViaMigrator(l.svcCtx, rec, delOldContainer); err != nil {
				l.Errorf("Error in UpdateSelfViaMigrator: %v", err)
			}
			return
		}
		if err := utiles.UpdateContainer(l.svcCtx, rec, delOldContainer); err != nil {
			l.Errorf("Error in UpdateContainer: %v", err)
		}
	}()

	resp.Code = 200
	resp.Msg = "success"
	resp.Data = map[string]string{"taskID": rec.ID, "recordID": rec.ID}
	return resp, nil
}
