package container

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/onlyLTY/dockerCopilot/internal/utiles/composefile"
	"github.com/zeromicro/go-zero/core/logx"
)

type AdoptLogic struct {
	logx.Logger
	ctx    context.Context
	svcCtx *svc.ServiceContext
}

func NewAdoptLogic(ctx context.Context, svcCtx *svc.ServiceContext) *AdoptLogic {
	return &AdoptLogic{Logger: logx.WithContext(ctx), ctx: ctx, svcCtx: svcCtx}
}

// Adopt 把已有容器采纳为 compose 栈。
//
//  1. switch=false（默认）：返回生成的 compose 配置与必需变量，不写盘、不动容器；
//  2. switch=true：校验并写入配置 → 后台执行切换（备份原容器、按原配置创建带
//     compose 标签的新容器、确认运行），任一步失败自动回滚。返回 taskID，
//     进度与结论通过 /api/progress/:taskid 查询。
//
// 环境变量等敏感值写成 ${DC_ADOPT_...?} 引用，切换时由 stacks/.env 或原容器
// 环境变量在服务端解析，不会以明文写入 compose 文件。
func (l *AdoptLogic) Adopt(req *types.AdoptContainerReq) (resp *types.Resp, err error) {
	resp = &types.Resp{}

	preview, prepErr := composefile.PreviewAdoption(l.ctx, l.svcCtx.DockerClient, req.Id)
	if prepErr != nil {
		resp.Code, resp.Msg = 400, prepErr.Error()
		resp.Data = map[string]interface{}{}
		return resp, nil
	}
	if strings.TrimSpace(req.Filename) != "" {
		preview.Filename = strings.TrimSpace(req.Filename)
	}
	data := map[string]interface{}{
		"filename":    preview.Filename,
		"serviceName": preview.ServiceName,
		"projectName": preview.ProjectName,
		"content":     preview.Content,
		"requiredEnv": preview.RequiredEnv,
		"warnings":    preview.Warnings,
		"switched":    false,
	}
	if !req.Switch {
		resp.Code, resp.Msg = 200, "已生成采纳配置（未切换）"
		resp.Data = data
		return resp, nil
	}

	// 目标文件已存在则拒绝，避免覆盖用户手写配置
	if _, readErr := l.svcCtx.ComposeStore.Read(preview.Filename); readErr == nil {
		resp.Code, resp.Msg = 409, "同名 compose 文件已存在，请换一个 filename 或先手动处理"
		resp.Data = data
		return resp, nil
	}
	// 变量值由预览携带（服务端内存），校验通过后仍不落盘
	if saveErr := l.svcCtx.ComposeStore.SaveAdoptionFile(preview.Filename, preview.Content, preview.EnvValues()); saveErr != nil {
		resp.Code, resp.Msg = 400, "生成的配置未通过校验，已中止（容器未改动）：" + saveErr.Error()
		resp.Data = data
		return resp, nil
	}

	taskID := uuid.NewString()
	containerName := strings.TrimPrefix(preview.Filename, ".yml")
	l.svcCtx.UpdateProgress(taskID, svc.TaskProgress{
		TaskID: taskID, Percentage: 0, Name: preview.ServiceName,
		Message: "准备采纳 " + preview.ServiceName, IsDone: false,
	})
	go l.runAdoption(taskID, preview)

	data["switched"] = true
	data["taskID"] = taskID
	data["backupContainer"] = preview.BackupName()
	data["rollbackHint"] = "失败会自动回滚；也可手动 docker rename <备份容器> <原名> 后启动"
	_ = containerName
	resp.Code, resp.Msg = 200, "已开始采纳，进度见 /api/progress/"+taskID
	resp.Data = data
	return resp, nil
}

// runAdoption 在后台执行切换，并把进度与结论写入 ProgressStore。
func (l *AdoptLogic) runAdoption(taskID string, preview *composefile.AdoptionPreview) {
	defer func() {
		if r := recover(); r != nil {
			l.Errorf("采纳过程 panic: %v", r)
			l.svcCtx.UpdateProgress(taskID, svc.TaskProgress{
				TaskID: taskID, Percentage: 0, Name: preview.ServiceName,
				Message: "采纳过程异常终止", DetailMsg: fmt.Sprint(r), IsDone: true,
			})
		}
	}()
	outcome, err := l.svcCtx.ComposeExecutor.AdoptContainer(l.ctx, preview, preview.Filename,
		func(percent int, message string) {
			l.svcCtx.UpdateProgress(taskID, svc.TaskProgress{
				TaskID: taskID, Percentage: percent, Name: preview.ServiceName,
				Message: message, IsDone: false,
			})
		})
	if err != nil {
		l.Errorf("采纳失败: %v", err)
		detail := err.Error()
		if outcome != nil && outcome.RolledBack {
			detail += "；已回滚，原容器继续运行"
		}
		l.svcCtx.UpdateProgress(taskID, svc.TaskProgress{
			TaskID: taskID, Percentage: 0, Name: preview.ServiceName,
			Message: "采纳失败", DetailMsg: detail, IsDone: true,
		})
		return
	}
	l.svcCtx.UpdateProgress(taskID, svc.TaskProgress{
		TaskID: taskID, Percentage: 100, Name: preview.ServiceName,
		Message: "采纳完成，容器已由 compose 栈 " + preview.Filename + " 接管",
		DetailMsg: "备份容器：" + outcome.BackupContainer, IsDone: true,
	})
}
