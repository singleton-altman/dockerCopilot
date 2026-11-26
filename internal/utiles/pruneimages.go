package utiles

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/image"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/zeromicro/go-zero/core/logx"
)

// PrunableImage 一个待清理镜像的摘要（不含完整 RepoTags，避免前端展示噪音）。
type PrunableImage struct {
	ID   string   `json:"id"`
	Tags []string `json:"tags,omitempty"`
	Size int64    `json:"size"`
}

// ListPrunableImages 列出可安全清理的镜像：
//  - danglingOnly=true：仅 <none> 悬空镜像；
//  - 否则：所有未被任何容器引用（包括已停止容器）的镜像。
// 复用 GetImagesList 已计算好的 InUsed 标记，不重复遍历容器。
func ListPrunableImages(ctx *svc.ServiceContext, danglingOnly bool) ([]PrunableImage, error) {
	all, err := GetImagesList(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]PrunableImage, 0)
	for _, img := range all {
		if img.InUsed {
			continue
		}
		tags := img.Summary.RepoTags
		isDangling := len(tags) == 0 || (len(tags) == 1 && tags[0] == "<none>:<none>")
		if danglingOnly && !isDangling {
			continue
		}
		result = append(result, PrunableImage{
			ID:   img.ID,
			Tags: tags,
			Size: img.Size,
		})
	}
	return result, nil
}

// RemoveImagesByIDs 按 ID 逐个删除镜像；返回成功删除的 ID 与失败详情。
// 单个失败不中断其余清理（例如某镜像被新启动的容器引用）。
func RemoveImagesByIDs(ctx *svc.ServiceContext, ids []string) (removed []string, failures []string) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		_, err := ctx.DockerClient.ImageRemove(context.Background(), id, image.RemoveOptions{})
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", id[:minLen(id, 12)], err))
			continue
		}
		logx.Infof("已清理镜像 %s", id[:minLen(id, 12)])
		removed = append(removed, id)
	}
	return
}

func minLen(s string, n int) int {
	if len(s) < n {
		return len(s)
	}
	return n
}
