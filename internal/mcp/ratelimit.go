package mcp

import (
	"net"
	"sync"
	"time"
)

// authLimiter 按客户端 IP 记录 /mcp 鉴权失败次数：
// 连续失败达到阈值后进入惩罚期，期间直接拒绝，缓解公网暴破。
// 成功鉴权会清除该 IP 的失败记录。实例内有效，重启后清零。
type authLimiter struct {
	mu      sync.Mutex
	fails   map[string]*authFailures
	window  time.Duration // 失败计数的统计窗口
	maxFails int           // 窗口内允许的最大失败次数
	penalty time.Duration // 触发后的封禁时长
}

type authFailures struct {
	count        int
	firstFailure time.Time
	blockedUntil time.Time
}

const (
	authFailWindow   = 15 * time.Minute
	authFailMax      = 8
	authFailPenalty  = 15 * time.Minute
)

func newAuthLimiter() *authLimiter {
	return &authLimiter{
		fails:   make(map[string]*authFailures),
		window:  authFailWindow,
		maxFails: authFailMax,
		penalty: authFailPenalty,
	}
}

// clientIP 从 RemoteAddr 提取 IP（去掉端口），解析失败时退回原始串。
func clientIP(remoteAddr string) string {
	if ip, _, err := net.SplitHostPort(remoteAddr); err == nil && ip != "" {
		return ip
	}
	return remoteAddr
}

// blocked 返回该 IP 当前是否处于封禁期以及剩余时长。
func (l *authLimiter) blocked(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.fails[ip]
	if !ok {
		return false, 0
	}
	now := time.Now()
	if !rec.blockedUntil.IsZero() && now.Before(rec.blockedUntil) {
		return true, rec.blockedUntil.Sub(now)
	}
	// 惩罚期已过：解除封禁并清零，给正常重试机会。
	if !rec.blockedUntil.IsZero() {
		delete(l.fails, ip)
	}
	return false, 0
}

// recordFailure 记录一次失败；达到阈值时进入封禁期，返回是否封禁及剩余时长。
func (l *authLimiter) recordFailure(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	rec, ok := l.fails[ip]
	if !ok || now.Sub(rec.firstFailure) > l.window {
		rec = &authFailures{firstFailure: now}
		l.fails[ip] = rec
	}
	rec.count++
	if rec.count >= l.maxFails {
		rec.blockedUntil = now.Add(l.penalty)
		return true, l.penalty
	}
	return false, 0
}

// recordSuccess 鉴权成功后清除该 IP 的失败记录。
func (l *authLimiter) recordSuccess(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, ip)
}

// sweep 清理超出统计窗口的失败记录，防止 map 无界增长。
// 在失败记录写入时惰性触发，无需后台协程。
func (l *authLimiter) sweepLocked(now time.Time) {
	if len(l.fails) <= 256 {
		return
	}
	for ip, rec := range l.fails {
		if now.Sub(rec.firstFailure) > l.window &&
			(rec.blockedUntil.IsZero() || now.After(rec.blockedUntil)) {
			delete(l.fails, ip)
		}
	}
}
