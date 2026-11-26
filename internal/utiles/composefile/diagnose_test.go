package composefile

import (
	"strings"
	"testing"
)

func TestDiagnoseOutputAddressPool(t *testing.T) {
	out := "Network dc-x_default Creating \n" +
		"failed to create network dc-x_default: Error response from daemon: could not find an available, non-overlapping IPv4 address pool among the defaults to assign to the network"
	hints := diagnoseOutput(out)
	if len(hints) != 1 {
		t.Fatalf("应识别 1 条地址池提示, got %d: %v", len(hints), hints)
	}
	if !strings.Contains(hints[0], "地址池已耗尽") || !strings.Contains(hints[0], "/api/networks/orphans") {
		t.Fatalf("提示应包含可操作指引: %s", hints[0])
	}
}

func TestDiagnoseOutputNameConflict(t *testing.T) {
	out := `Error response from daemon: Conflict. The container name "/web" is already in use by container "abc". You have to remove (or rename) that container`
	hints := diagnoseOutput(out)
	if len(hints) != 1 || !strings.Contains(hints[0], "容器名冲突") {
		t.Fatalf("应识别容器名冲突: %v", hints)
	}
}

func TestDiagnoseOutputPortInUse(t *testing.T) {
	for _, out := range []string{
		"Error response from daemon: driver failed programming external connectivity: Bind for 0.0.0.0:8080 failed: port is already allocated",
		"listen tcp 0.0.0.0:8080: bind: address already in use",
	} {
		hints := diagnoseOutput(out)
		if len(hints) != 1 || !strings.Contains(hints[0], "端口") {
			t.Fatalf("应识别端口占用 (%s): %v", out, hints)
		}
	}
}

// orphan 警告属于正常提示，不进入可操作失败摘要，只保留在原始输出里。
func TestDiagnoseOutputOrphanStaysInOutputOnly(t *testing.T) {
	hints := diagnoseOutput("time=\"...\" level=warning msg=\"Found orphan containers (musix-redis) for this project.\"")
	if len(hints) != 0 {
		t.Fatalf("orphan 警告不应产生提示, got %v", hints)
	}
}

func TestDiagnoseOutputCleanOutputHasNoHints(t *testing.T) {
	if hints := diagnoseOutput(" Container web Started \n"); len(hints) != 0 {
		t.Fatalf("正常输出不应产生提示: %v", hints)
	}
}

func TestSanitizedComposeName(t *testing.T) {
	cases := map[string]string{
		"Web_App-1":     "web_app-1",
		"--evil--":      "evil",
		"a b/c":         "abc",
		"容器名":           "",
		"ok-123":        "ok-123",
		strings.Repeat("x", 200): strings.Repeat("x", 100),
	}
	for in, want := range cases {
		if got := sanitizedComposeName(in); got != want {
			t.Fatalf("sanitizedComposeName(%q) = %q, want %q", in, got, want)
		}
	}
	if !isSafeComposeName("web-1") {
		t.Fatal("合法名称不应被拒绝")
	}
	for _, bad := range []string{"-x", "a b", "a/b", "", "Web"} {
		if isSafeComposeName(bad) {
			t.Fatalf("%q 应被判定为不安全", bad)
		}
	}
}
