package mcp

import (
	"testing"
	"time"
)

func TestAuthLimiterBlocksAfterMaxFailures(t *testing.T) {
	l := newAuthLimiter()
	ip := "1.2.3.4"
	// 前 maxFails-1 次只累计，不封禁
	for i := 0; i < l.maxFails-1; i++ {
		blocked, _ := l.recordFailure(ip)
		if blocked {
			t.Fatalf("第 %d 次失败不应封禁", i+1)
		}
	}
	// 第 maxFails 次触发封禁
	blocked, remaining := l.recordFailure(ip)
	if !blocked {
		t.Fatalf("达到阈值后应封禁")
	}
	if remaining <= 0 {
		t.Fatalf("封禁剩余时长应大于 0")
	}
	if b, _ := l.blocked(ip); !b {
		t.Fatalf("封禁期内 blocked 应返回 true")
	}
}

func TestAuthLimiterSuccessClearsFailures(t *testing.T) {
	l := newAuthLimiter()
	ip := "5.6.7.8"
	for i := 0; i < l.maxFails-1; i++ {
		l.recordFailure(ip)
	}
	l.recordSuccess(ip)
	blocked, _ := l.recordFailure(ip)
	if blocked {
		t.Fatalf("成功鉴权后失败计数应清零，不应立即封禁")
	}
}

func TestAuthLimiterPerIP(t *testing.T) {
	l := newAuthLimiter()
	a, b := "1.1.1.1", "2.2.2.2"
	for i := 0; i < l.maxFails+1; i++ {
		l.recordFailure(a)
	}
	if blocked, _ := l.blocked(b); blocked {
		t.Fatalf("不同 IP 不应被连带封禁")
	}
	if blocked, _ := l.blocked(a); !blocked {
		t.Fatalf("触发封禁的 IP 应处于封禁期")
	}
}

func TestAuthLimiterPenaltyExpires(t *testing.T) {
	l := newAuthLimiter()
	l.penalty = 50 * time.Millisecond
	ip := "9.9.9.9"
	for i := 0; i < l.maxFails; i++ {
		l.recordFailure(ip)
	}
	time.Sleep(80 * time.Millisecond)
	if blocked, _ := l.blocked(ip); blocked {
		t.Fatalf("惩罚期过后应解除封禁")
	}
}

func TestClientIP(t *testing.T) {
	if got := clientIP("10.0.0.1:12345"); got != "10.0.0.1" {
		t.Fatalf("clientIP = %q, want 10.0.0.1", got)
	}
	if got := clientIP("no-port"); got != "no-port" {
		t.Fatalf("clientIP = %q, want no-port", got)
	}
}
