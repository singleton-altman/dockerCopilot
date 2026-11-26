package utiles

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/onlyLTY/dockerCopilot/internal/config"
	"github.com/zeromicro/go-zero/core/logx"
)

// 本 fork 独立发布：版本源与升级包均来自 singleton-altman/dockerCopilot。
const (
	versionRepoURL         = "https://raw.githubusercontent.com/singleton-altman/dockerCopilot/UGREEN/version"
	releaseBaseDownloadURL = "https://github.com/singleton-altman/dockerCopilot/releases/download"
	channelSuffixUGRN      = "-UGREEN"
	channelSuffixFNS       = "-FNOS"
	remoteVersionCacheTTL  = 10 * time.Minute
	versionFetchTimeout    = 5 * time.Second
)

// NormalizeChannelVersion 去掉前导 v 与渠道后缀（-UGREEN/-FNOS），
// 只保留语义版本用于本地/远程比较：
// v2.2.2-UGREEN、2.2.2、v2.2.2 视为同一版本（镜像内无 v，分支文件/渠道包带 v）。
func NormalizeChannelVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimSuffix(v, channelSuffixUGRN)
	v = strings.TrimSuffix(v, channelSuffixFNS)
	return v
}

// remoteVersionCache 缓存最近一次成功/失败的探测结果，避免每次打开版本页都阻塞在境外请求上。
// 后台刷新由 StartRemoteVersionRefresher 驱动；TTL 内的 version 接口直接返回缓存。
type remoteVersionCache struct {
	mu        sync.RWMutex
	version   string
	fetchedAt time.Time
	err       error
}

var versionCache remoteVersionCache

// GetRemoteVersion 返回规范化后的远程版本。
// 优先使用 TTL 内的缓存；缓存过期时同步拉取并刷新。
// 版本源为编译期固定常量（不接受任何外部 URL/代理输入），杜绝 SSRF。
func GetRemoteVersion() (string, error) {
	versionCache.mu.RLock()
	fresh := time.Since(versionCache.fetchedAt) < remoteVersionCacheTTL
	cachedVer, cachedErr := versionCache.version, versionCache.err
	versionCache.mu.RUnlock()
	if fresh {
		if cachedErr != nil {
			return "0.0.0", cachedErr
		}
		return cachedVer, nil
	}
	return refreshRemoteVersion()
}

// refreshRemoteVersion 实际请求版本源并刷新缓存。失败时缓存错误，避免接口反复卡在超时上。
func refreshRemoteVersion() (string, error) {
	remoteVersion, err := fetchVersionFromURL(versionRepoURL)
	if err != nil {
		return cacheRemoteVersion("", err)
	}
	remoteVersion = NormalizeChannelVersion(remoteVersion)

	localVersion := config.Version
	if strings.Contains(localVersion, channelSuffixFNS) {
		logx.Info("飞牛版本，无需在线更新")
		return cacheRemoteVersion(NormalizeChannelVersion(localVersion), nil)
	}
	normalized := NormalizeChannelVersion(localVersion)
	if normalized == remoteVersion {
		logx.Info("版本一致:", normalized)
	} else {
		logx.Infof("版本不一致! 本地: %s, 远程: %s", normalized, remoteVersion)
	}
	return cacheRemoteVersion(remoteVersion, nil)
}

func cacheRemoteVersion(version string, err error) (string, error) {
	versionCache.mu.Lock()
	versionCache.version, versionCache.err, versionCache.fetchedAt = version, err, time.Now()
	versionCache.mu.Unlock()
	if err != nil {
		return "0.0.0", err
	}
	return version, nil
}

// StartRemoteVersionRefresher 后台定期刷新远程版本缓存，
// 让 /api/version?type=remote 始终读到近期结果，不在请求路径上等待。
func StartRemoteVersionRefresher(ctx context.Context) {
	go func() {
		// 启动时异步拉一次，不阻塞服务启动
		refreshRemoteVersion()
		ticker := time.NewTicker(remoteVersionCacheTTL)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshRemoteVersion()
			}
		}
	}()
}

func fetchVersionFromURL(rawURL string) (string, error) {
	client := &http.Client{
		Timeout:   versionFetchTimeout,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment},
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("获取远程版本失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("获取远程版本 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}
