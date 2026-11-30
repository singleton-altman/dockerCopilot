package mcp

import (
	"strings"
	"testing"
)

func TestToolPolicyFiltersTools(t *testing.T) {
	r := NewRegistry(nil)
	tools := r.Tools()

	readOnly := r.FilterToolsByPolicy(tools, ToolPolicyReadOnly, nil)
	for _, tool := range readOnly {
		if tool.Name == "stop_container" || tool.Name == "write_compose_file" {
			t.Fatalf("read-only policy exposed mutating tool: %s", tool.Name)
		}
	}

	allowlist := r.FilterToolsByPolicy(tools, ToolPolicyAllowlist,
		[]string{"list_containers", "stop_container"})
	if len(allowlist) != 2 {
		t.Fatalf("allowlist size: %d", len(allowlist))
	}

	if !r.ToolAllowed("list_containers", ToolPolicyReadOnly, nil) {
		t.Fatal("read-only list_containers should be allowed")
	}
	if r.ToolAllowed("stop_container", ToolPolicyReadOnly, nil) {
		t.Fatal("read-only stop_container should be denied")
	}
}

func TestMaskDotenvSecrets(t *testing.T) {
	in := strings.Join([]string{
		"# 注释行保留",
		"TZ=Asia/Shanghai",
		"POSTGRES_PASSWORD=super-secret",
		"DB_USER=plain-user",
		"MUSIX_SECRET=abc",
		"ENABLE_DEBUG=false",
		"ACCESS_TOKEN=tok123",
		"INLINE_SECRET = spaced-value",
		"NO_EQUALS_LINE",
	}, "\n")

	out := maskDotenvSecrets(in)

	if !strings.Contains(out, "# 注释行保留") {
		t.Fatalf("注释行不应被改动")
	}
	if !strings.Contains(out, "TZ=Asia/Shanghai") {
		t.Fatalf("非密钥行应原样保留")
	}
	if !strings.Contains(out, "DB_USER=plain-user") {
		t.Fatalf("非密钥行应原样保留")
	}
	if !strings.Contains(out, "ENABLE_DEBUG=false") {
		t.Fatalf("普通布尔行应原样保留")
	}
	for _, secret := range []string{"super-secret", "tok123", "spaced-value"} {
		if strings.Contains(out, secret) {
			t.Fatalf("密钥值 %q 不应出现在输出中", secret)
		}
	}
	for _, key := range []string{"POSTGRES_PASSWORD=******", "MUSIX_SECRET=******", "ACCESS_TOKEN=******", "INLINE_SECRET=******"} {
		if !strings.Contains(out, key) {
			t.Fatalf("疑似密钥的键应被脱敏: %s", key)
		}
	}
}

func TestIsDotenvLike(t *testing.T) {
	yes := []string{".env", ".env.musix"}
	for _, n := range yes {
		if !isDotenvLike(strings.TrimSpace(n)) {
			t.Fatalf("%q 应识别为 dotenv", n)
		}
	}
	no := []string{"compose.yaml", "env", ".envx", "x.env"}
	for _, n := range no {
		if isDotenvLike(n) {
			t.Fatalf("%q 不应识别为 dotenv", n)
		}
	}
}
