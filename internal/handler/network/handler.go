package network

import (
	"net/http"

	"github.com/onlyLTY/dockerCopilot/internal/logic/network"
	"github.com/onlyLTY/dockerCopilot/internal/svc"
	"github.com/onlyLTY/dockerCopilot/internal/types"
	"github.com/zeromicro/go-zero/rest/httpx"
)

func ListHandler(svcCtx *svc.ServiceContext) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		resp, _ := network.NewLogic(r.Context(), svcCtx).List()
		httpx.OkJsonCtx(r.Context(), w, resp)
	}
}

func CleanHandler(svcCtx *svc.ServiceContext) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req types.CleanNetworksReq
		if err := httpx.Parse(r, &req); err != nil {
			httpx.ErrorCtx(r.Context(), w, err)
			return
		}
		resp, _ := network.NewLogic(r.Context(), svcCtx).Clean(&req)
		httpx.OkJsonCtx(r.Context(), w, resp)
	}
}
