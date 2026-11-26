package composefile

import (
	"net/http"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/logic/composefile"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/zeromicro/go-zero/rest/httpx"
)

// PurgeTrashHandler 清空 compose 回收站。
// 查询参数 olderThanHours>0 时只清理早于该时长的条目（默认 0 = 全部清空）。
func PurgeTrashHandler(svcCtx *svc.ServiceContext) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hours := 0
		if raw := r.URL.Query().Get("olderThanHours"); raw != "" {
			if n, err := time.ParseDuration(raw + "h"); err == nil {
				hours = int(n / time.Hour)
			}
		}
		resp, _ := composefile.NewLogic(r.Context(), svcCtx).PurgeTrash(time.Duration(hours) * time.Hour)
		httpx.OkJsonCtx(r.Context(), w, resp)
	}
}
