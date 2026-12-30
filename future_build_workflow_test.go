package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// future-build.yml 的发布契约：共享标签只能由 future 分支 head 在守卫下按构建
// digest 移动；sha 标签只是 per-commit 便利标签，re-run 可能覆盖，不能当发布依据。
const futureBuildWorkflow = ".github/workflows/future-build.yml"

var (
	runSHA       = "0123456789abcdef0123456789abcdef01234567"
	otherSHA     = "89abcdef0123456789abcdef0123456789abcdef"
	debianDigest = "sha256:" + strings.Repeat("1", 64)
	alpineDigest = "sha256:" + strings.Repeat("2", 64)
)

type workflow struct {
	Concurrency *struct {
		Group  string `yaml:"group"`
		Cancel bool   `yaml:"cancel-in-progress"`
	} `yaml:"concurrency"`
	Jobs map[string]struct {
		If      string            `yaml:"if"`
		Outputs map[string]string `yaml:"outputs"`
		Steps   []struct {
			Name  string         `yaml:"name"`
			ID    string         `yaml:"id"`
			Uses  string         `yaml:"uses"`
			Shell string         `yaml:"shell"`
			Run   string         `yaml:"run"`
			With  map[string]any `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// loadFutureBuild 解析真实 workflow，并返回 digest 表达式已替换为真实值的 Promote 脚本。
func loadFutureBuild(t *testing.T) (workflow, string) {
	t.Helper()
	raw, err := os.ReadFile(futureBuildWorkflow)
	if err != nil {
		t.Fatalf("读取 workflow: %v", err)
	}
	var w workflow
	if err := yaml.Unmarshal(raw, &w); err != nil {
		t.Fatalf("解析 workflow: %v", err)
	}
	for _, step := range w.Jobs["image"].Steps {
		if strings.Contains(step.Run, "imagetools create") && strings.Contains(step.Run, "${IMAGE_NAME}@") {
			return w, strings.NewReplacer("${{ steps.build-debian.outputs.digest }}", debianDigest,
				"${{ steps.build-alpine.outputs.digest }}", alpineDigest).Replace(step.Run)
		}
	}
	t.Fatal("缺少按 digest 发布共享标签的 Promote 步骤")
	return w, ""
}

func requireWorkflowBash(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("workflow Bash 行为测试在 Linux CI 运行，避免 Windows/WSL 路径与环境差异")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("workflow 行为测试需要 bash: %v", err)
	}
}

// 结构契约：PR/非 future 触发不发布；共享标签不在构建阶段推送；发布只认 digest。
func TestFutureBuildPublishingContract(t *testing.T) {
	w, _ := loadFutureBuild(t)
	if c := w.Concurrency; c == nil || !c.Cancel || !strings.Contains(c.Group, "github.ref") || strings.Contains(c.Group, "github.sha") {
		t.Fatalf("concurrency 必须按 ref 取消旧构建: %+v", w.Concurrency)
	}
	image := w.Jobs["image"]
	if !strings.Contains(image.If, "pull_request") || !strings.Contains(image.If, "refs/heads/future") {
		t.Fatalf("image job 必须排除 PR 并限定 future 分支: %q", image.If)
	}
	for _, step := range image.Steps {
		if tags, ok := step.With["tags"].(string); ok && !strings.Contains(tags, "outputs.tags") &&
			(!strings.Contains(tags, "type=sha") || strings.Contains(tags, "type=raw")) {
			t.Fatalf("构建阶段只允许 per-commit 的 sha 标签: %q", tags)
		}
	}
}

func TestFutureBuildValidationAndImageScopeContract(t *testing.T) {
	w, _ := loadFutureBuild(t)
	validate := w.Jobs["validate"]
	if validate.Outputs["build_image"] != "${{ steps.image_scope.outputs.build_image }}" ||
		validate.Outputs["upstream_version"] != "${{ steps.upstream_version.outputs.version }}" {
		t.Fatalf("validate 输出契约不符: %v", validate.Outputs)
	}
	found := map[string]bool{}
	positions := map[string]int{}
	var frontendArtifact string
	frontendBuilds := 0
	for i, step := range validate.Steps {
		positions[step.Name] = i
		frontendBuilds += strings.Count(step.Run, "pnpm run build")
		switch step.Name {
		case "Checkout":
			found[step.Name] = step.Uses == "actions/checkout@v5" && fmt.Sprint(step.With["fetch-depth"]) == "0"
		case "Check project map":
			found[step.Name] = strings.TrimSpace(step.Run) == "python3 -B scripts/gen_project_map.py --check"
		case "Upload frontend for images":
			frontendArtifact, _ = step.With["name"].(string)
			found[step.Name] = step.Uses == "actions/upload-artifact@v7" && frontendArtifact != "" &&
				step.With["path"] == "static/out" && step.With["include-hidden-files"] == true && step.With["if-no-files-found"] == "error"
		case "Run go vet":
			found[step.Name] = strings.TrimSpace(step.Run) == "go vet ./..."
		case "Upload artifact":
			found[step.Name] = step.Uses == "actions/upload-artifact@v7" && fmt.Sprint(step.With["retention-days"]) == "7"
		case "Detect image build scope":
			found[step.Name] = step.ID == "image_scope" && step.Shell == "bash" && step.Run != ""
		}
	}
	for _, name := range []string{"Checkout", "Check project map", "Run go vet", "Upload artifact", "Detect image build scope"} {
		if !found[name] {
			t.Errorf("validate 缺少或配置错误: %s", name)
		}
	}
	embed, hasEmbed := positions["Embed frontend output"]
	if frontendBuilds != 1 || !found["Upload frontend for images"] || positions["Upload frontend for images"] <= embed {
		t.Error("validate 必须只构建一次前端，并在嵌入后上传完整的 static/out")
	}
	vet, hasVet := positions["Run go vet"]
	tests, hasTests := positions["Run Go tests"]
	if !hasEmbed || !hasVet || !hasTests || !(embed < vet && vet < tests) {
		t.Error("go vet 必须在嵌入前端后、Go 测试前执行")
	}
	image := w.Jobs["image"]
	if !strings.Contains(image.If, "needs.validate.outputs.build_image == 'true'") {
		t.Fatalf("image 缺少 build_image 守卫: %s", image.If)
	}
	for _, step := range image.Steps {
		if strings.Contains(step.Run, "pnpm run build") {
			t.Error("image 不应重新构建前端")
		}
		switch step.Name {
		case "Download validated frontend":
			found[step.Name] = step.Uses == "actions/download-artifact@v8" && step.With["name"] == frontendArtifact && step.With["path"] == "static/out"
		case "Build release artifacts":
			found[step.Name] = found["Download validated frontend"] && strings.Contains(step.Run, "bash scripts/build.sh docker-binaries --prebuilt-frontend") &&
				!strings.Contains(step.Run, "bash scripts/build.sh release")
		case "Build and push (Alpine)", "Build and push (Debian)":
			found[step.Name] = true
			platforms := fmt.Sprint(step.With["platforms"])
			if platforms != "linux/amd64,linux/arm64" || strings.Contains(platforms, "linux/386") || strings.Contains(platforms, "linux/arm/v7") {
				t.Errorf("%s 平台不符: %s", step.Name, platforms)
			}
			scope := "moxia-debian"
			if step.Name == "Build and push (Alpine)" {
				scope = "moxia-alpine"
			}
			if step.With["cache-from"] != "type=gha,scope="+scope || step.With["cache-to"] != "type=gha,mode=max,scope="+scope {
				t.Errorf("%s 缓存配置不符: %v", step.Name, step.With)
			}
		}
	}
	for _, name := range []string{"Build release artifacts", "Build and push (Alpine)", "Build and push (Debian)"} {
		if !found[name] {
			t.Errorf("image 缺少或配置错误: %s", name)
		}
	}
}

// git stub 输出 NUL 分隔文件名，并校验真实脚本传入的 diff 范围。
const imageScopeStubs = `
git() {
	case "$1" in
		cat-file) [[ "$2" == -e && "$3" == "${STUB_BEFORE}^{commit}" && -z "${STUB_INVALID:-}" ]] ;;
		diff)
			[[ "$2" == --no-renames && "$3" == --name-only && "$4" == -z && "$5" == "$STUB_BEFORE" && "$6" == "$GITHUB_SHA" ]] || return 2
			if [[ -n "${STUB_DIFF_FAIL:-}" ]]; then return 1; fi
			if (( ${#scope_files[@]} > 0 )); then printf '%s\0' "${scope_files[@]}"; fi ;;
		*) return 2 ;;
	esac
}
`

func TestFutureBuildImageScopeScript(t *testing.T) {
	requireWorkflowBash(t)
	w, _ := loadFutureBuild(t)
	var script string
	for _, step := range w.Jobs["validate"].Steps {
		if step.ID == "image_scope" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("缺少 image_scope 脚本")
	}
	for _, tc := range []struct {
		name, event, ref, before string
		files                    []string
		invalid, diffFail        bool
		want                     string
	}{
		{"manual", "workflow_dispatch", "refs/heads/future", "", nil, false, false, "true"},
		{"manual other ref", "workflow_dispatch", "refs/heads/other", "", nil, false, false, "true"},
		{"PR", "pull_request", "refs/heads/future", "", nil, false, false, "false"},
		{"other ref", "push", "refs/heads/other", "", nil, false, false, "false"},
		{"docs only", "push", "refs/heads/future", otherSHA, []string{"README.md", "docs/development.md", ".gitignore"}, false, false, "false"},
		{"metadata only", "push", "refs/heads/future", otherSHA, []string{"LICENSE", "NOTICE", ".gitattributes"}, false, false, "false"},
		{"Go", "push", "refs/heads/future", otherSHA, []string{"README.md", "main.go"}, false, false, "true"},
		{"workflow", "push", "refs/heads/future", otherSHA, []string{".github/workflows/future-build.yml"}, false, false, "true"},
		{"build script", "push", "refs/heads/future", otherSHA, []string{"scripts/build.sh"}, false, false, "true"},
		{"zero SHA", "push", "refs/heads/future", strings.Repeat("0", 40), nil, false, false, "true"},
		{"invalid SHA", "push", "refs/heads/future", "invalid", nil, true, false, "true"},
		{"empty before", "push", "refs/heads/future", "", nil, false, false, "true"},
		{"empty diff", "push", "refs/heads/future", otherSHA, nil, false, false, "true"},
		{"doc filename whitespace", "push", "refs/heads/future", otherSHA, []string{"docs/a b\ncode.go", "read me.md"}, false, false, "false"},
		{"code filename newline", "push", "refs/heads/future", otherSHA, []string{"README.md\nmain.go"}, false, false, "true"},
		{"product moved into docs", "push", "refs/heads/future", otherSHA, []string{"web/public/logo.svg", "docs/logo.svg"}, false, false, "true"},
		{"product renamed to markdown", "push", "refs/heads/future", otherSHA, []string{"main.go", "main.md"}, false, false, "true"},
		{"document moved", "push", "refs/heads/future", otherSHA, []string{"README.md", "docs/README.md"}, false, false, "false"},
		{"diff failure", "push", "refs/heads/future", otherSHA, nil, false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rendered := strings.NewReplacer("${{ github.event_name }}", tc.event,
				"${{ github.ref }}", tc.ref, "${{ github.event.before }}", tc.before).Replace(script)
			if strings.Contains(rendered, "${{") {
				t.Fatal("存在未替换的 GitHub 表达式")
			}
			// Bash 将每个参数作为一个文件名输出，避免环境变量无法携带 NUL。
			cmd := exec.Command("bash", append([]string{"-c", "scope_files=(\"$@\")\n" + imageScopeStubs + rendered, "image-scope"}, tc.files...)...)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=result", "GITHUB_SHA=" + runSHA,
				"STUB_BEFORE=" + tc.before}
			if tc.invalid {
				cmd.Env = append(cmd.Env, "STUB_INVALID=1")
			}
			if tc.diffFail {
				cmd.Env = append(cmd.Env, "STUB_DIFF_FAIL=1")
			}
			out, err := cmd.CombinedOutput()
			if tc.diffFail {
				if err == nil {
					t.Fatal("git diff 失败必须使步骤失败")
				}
				return
			}
			if err != nil {
				t.Fatalf("scope 脚本失败: %v\n%s", err, out)
			}
			got, err := os.ReadFile(filepath.Join(dir, "result"))
			if err != nil || string(got) != "build_image="+tc.want+"\n" {
				t.Fatalf("输出=%q err=%v，期望 build_image=%s", got, err, tc.want)
			}
		})
	}
}

// promoteStubs 顶替 gh 与 docker，记录每次 create 并把 create 的 digest 回放给 inspect。
const promoteStubs = `
gh() {
	if [ -n "${STUB_GH_FAIL:-}" ]; then printf '%s\n' "${STUB_HEAD:-}"; return 1; fi
	printf '%s\n' "${STUB_HEAD:-}"
}
docker() {
	if [ "${3:-}" = "create" ]; then
		echo "CREATE $*" >&2
		for arg in "$@"; do case "$arg" in *"@sha256:"*) stub_last="${arg##*@}" ;; esac; done
		if [ -n "${STUB_CREATE_FAIL:-}" ]; then return 1; fi
		return 0
	fi
	if [ -n "${STUB_INSPECT_FAIL:-}" ]; then return 1; fi
	if [ -n "${STUB_INSPECT_OUT:-}" ]; then echo "${STUB_INSPECT_OUT}"; else echo "${stub_last:-}"; fi
}
`

func runPromote(t *testing.T, script string, stubEnv ...string) (string, bool) {
	t.Helper()
	cmd := exec.Command("bash", "-c", promoteStubs+script)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "IMAGE_NAME=ghcr.io/example/moxia",
		"GITHUB_REPOSITORY=example/moxia", "GITHUB_SHA=" + runSHA}, stubEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err != nil
}

// 行为契约：head 匹配才发布两个变体；head 前进则零发布；查询/发布/校验失败都不是成功。
func TestFutureBuildPromoteScript(t *testing.T) {
	_, script := loadFutureBuild(t)
	for _, tc := range []struct {
		name        string
		env         []string
		wantFail    bool
		wantCreates int
	}{
		{"head 匹配时两个变体都发布", []string{"STUB_HEAD=" + runSHA}, false, 2},
		{"head 已前进时不发布共享标签", []string{"STUB_HEAD=" + otherSHA}, false, 0},
		{"head 查询失败必须失败", []string{"STUB_GH_FAIL=1"}, true, 0},
		{"head 查询有部分输出仍须失败", []string{"STUB_GH_FAIL=1", "STUB_HEAD=" + runSHA}, true, 0},
		{"create 失败必须失败", []string{"STUB_HEAD=" + runSHA, "STUB_CREATE_FAIL=1"}, true, 1},
		{"inspect 失败必须失败", []string{"STUB_HEAD=" + runSHA, "STUB_INSPECT_FAIL=1"}, true, 1},
		{"inspect 不匹配必须失败", []string{"STUB_HEAD=" + runSHA, "STUB_INSPECT_OUT=" + alpineDigest}, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, failed := runPromote(t, script, tc.env...)
			if creates := strings.Count(out, "CREATE "); failed != tc.wantFail || creates != tc.wantCreates {
				t.Fatalf("failed=%v creates=%d，期望 %v/%d\n%s", failed, creates, tc.wantFail, tc.wantCreates, out)
			}
		})
	}
}
