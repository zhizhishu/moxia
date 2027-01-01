package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	If      string            `yaml:"if"`
	Needs   []string          `yaml:"needs"`
	Outputs map[string]string `yaml:"outputs"`
	Steps   []workflowStep    `yaml:"steps"`
}

type workflowStep struct {
	Name  string            `yaml:"name"`
	ID    string            `yaml:"id"`
	Uses  string            `yaml:"uses"`
	Shell string            `yaml:"shell"`
	Run   string            `yaml:"run"`
	Dir   string            `yaml:"working-directory"`
	Env   map[string]string `yaml:"env"`
	With  map[string]any    `yaml:"with"`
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
	for _, guard := range []string{"github.event_name != 'pull_request'", "github.ref == 'refs/heads/future'", "needs.validate.outputs.build_image == 'true'"} {
		if !strings.Contains(image.If, guard) || strings.Contains(image.If, "||") {
			t.Fatalf("image job 必须同时排除 PR、限定 future 分支并检查范围: %q", image.If)
		}
	}
	metadata := map[string]bool{}
	for _, step := range image.Steps {
		if strings.HasPrefix(step.Uses, "docker/metadata-action@") {
			tags := strings.TrimSpace(fmt.Sprint(step.With["tags"]))
			if !strings.HasPrefix(tags, "type=sha,") || strings.ContainsAny(tags, "\r\n") {
				t.Fatalf("构建阶段只允许 per-commit 的 sha 标签: %q", tags)
			}
			metadata[fmt.Sprintf("${{ steps.%s.outputs.tags }}", step.ID)] = true
		}
		if strings.HasPrefix(step.Uses, "docker/build-push-action@") && !metadata[fmt.Sprint(step.With["tags"])] {
			t.Fatalf("%s 必须使用 sha 标签", step.Name)
		}
	}
}

func TestFutureBuildValidationAndImageScopeContract(t *testing.T) {
	w, _ := loadFutureBuild(t)
	validate, web := w.Jobs["validate"], w.Jobs["validate-web"]
	if len(validate.Needs) != 0 || len(web.Needs) != 0 {
		t.Fatal("Go 和前端验证必须能并行启动")
	}
	if validate.Outputs["build_image"] != "${{ steps.image_scope.outputs.build_image }}" || web.Outputs["version"] != "${{ steps.version.outputs.version }}" {
		t.Fatalf("验证输出契约不符: %v / %v", validate.Outputs, web.Outputs)
	}
	var checkout, scope, projectMap, placeholder, vet, tests bool
	for _, step := range validate.Steps {
		switch {
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			checkout = fmt.Sprint(step.With["fetch-depth"]) == "0"
		case step.ID == "image_scope":
			scope = step.Shell == "bash" && step.Env["BEFORE"] == "${{ github.event.before }}"
		case strings.Contains(step.Run, "touch static/out/.keep"):
			placeholder = true
		case strings.TrimSpace(step.Run) == "python3 -B scripts/gen_project_map.py --check":
			projectMap = true
		case strings.TrimSpace(step.Run) == "go vet ./...":
			vet = placeholder
		case strings.TrimSpace(step.Run) == "go test -count=1 ./...":
			tests = placeholder
		case strings.HasPrefix(step.Uses, "actions/upload-artifact@"):
			t.Error("不能发布含占位前端的二进制")
		}
	}
	if !checkout || !scope || !projectMap || !vet || !tests {
		t.Fatal("validate 须检出完整历史、检查范围和项目地图，并用占位前端执行 vet 与全量 Go 测试")
	}

	var installed, regressions, typeChecked, built, exported bool
	var frontendArtifact string
	for _, step := range web.Steps {
		switch strings.TrimSpace(step.Run) {
		case "pnpm install --frozen-lockfile":
			installed = step.Dir == "web"
		case "pnpm test":
			regressions = installed && step.Dir == "web"
		case "pnpm run type-check":
			typeChecked = installed && step.Dir == "web"
		}
		if strings.Contains(step.Run, "pnpm run build") {
			built = regressions && typeChecked && step.Dir == "web" && strings.Contains(step.Run, "steps.version.outputs.version")
		}
		if strings.Contains(step.Run, "mv web/out static/out") {
			exported = built
		}
		if strings.HasPrefix(step.Uses, "actions/upload-artifact@") && exported && step.With["path"] == "static/out" &&
			step.With["include-hidden-files"] == true && step.With["if-no-files-found"] == "error" {
			frontendArtifact, _ = step.With["name"].(string)
		}
	}
	builds := 0
	for _, job := range w.Jobs {
		for _, step := range job.Steps {
			builds += strings.Count(step.Run, "pnpm run build")
		}
	}
	if builds != 1 || !strings.Contains(frontendArtifact, "${{ github.sha }}") {
		t.Fatal("validate-web 必须在回归和类型检查通过后构建一次，按提交上传完整 static/out")
	}
	for _, name := range []string{"binary", "image"} {
		job := w.Jobs[name]
		if !slices.Contains(job.Needs, "validate") || !slices.Contains(job.Needs, "validate-web") {
			t.Fatalf("%s 必须等待两路验证", name)
		}
		var downloaded, compiled, uploaded bool
		for _, step := range job.Steps {
			switch {
			case strings.HasPrefix(step.Uses, "actions/setup-node@"), strings.HasPrefix(step.Uses, "pnpm/action-setup@"):
				t.Errorf("%s 不应重新安装前端工具链", name)
			case strings.HasPrefix(step.Uses, "actions/download-artifact@"):
				downloaded = step.With["name"] == frontendArtifact && step.With["path"] == "static/out" && step.With["run-id"] == nil
			case strings.Contains(step.Run, "needs.validate-web.outputs.version"):
				compiled = downloaded && ((name == "image" && strings.Contains(step.Run, "bash scripts/build.sh docker-binaries --prebuilt-frontend")) ||
					(name == "binary" && strings.Contains(step.Run, "go build") && strings.Contains(step.Run, "-o build/moxia-future")))
			case strings.HasPrefix(step.Uses, "actions/upload-artifact@"):
				uploaded = compiled && step.With["path"] == "build/moxia-future" && fmt.Sprint(step.With["retention-days"]) == "7"
			}
		}
		if !compiled || (name == "binary" && !uploaded) {
			t.Errorf("%s 必须下载同次运行的已验证前端，再构建发布产物", name)
		}
	}
	found := map[string]bool{}
	for _, step := range w.Jobs["image"].Steps {
		switch step.Name {
		case "Build and push (Alpine)", "Build and push (Debian)":
			found[step.Name] = strings.HasPrefix(step.Uses, "docker/build-push-action@") && step.With["push"] == true
			platforms := fmt.Sprint(step.With["platforms"])
			if platforms != "linux/amd64,linux/arm64" {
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
	for _, name := range []string{"Build and push (Alpine)", "Build and push (Debian)"} {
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
			if strings.Contains(script, "${{") {
				t.Fatal("存在未替换的 GitHub 表达式")
			}
			// Bash 将每个参数作为一个文件名输出，避免环境变量无法携带 NUL。
			cmd := exec.Command("bash", append([]string{"-c", "scope_files=(\"$@\")\n" + imageScopeStubs + script, "image-scope"}, tc.files...)...)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=result", "GITHUB_SHA=" + runSHA,
				"STUB_BEFORE=" + tc.before, "BEFORE=" + tc.before, "GITHUB_EVENT_NAME=" + tc.event, "GITHUB_REF=" + tc.ref}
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

// Exercise the reusable workflow's real path classifier, including failed diffs and renames.
func TestRaceChangeScopeScript(t *testing.T) {
	requireWorkflowBash(t)
	raw, err := os.ReadFile(".github/workflows/race-test.yml")
	if err != nil {
		t.Fatal(err)
	}
	var race struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &race); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, step := range race.Jobs["static"].Steps {
		if step.ID == "scope" {
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("missing race change scope script")
	}
	for _, tc := range []struct {
		name, event, base, stub string
		files                   []string
		wantRace, wantWeb       bool
	}{
		{"web", "push", otherSHA, "", []string{"web/a b\nc.tsx", "docs/x", "README.md"}, false, true},
		{"metadata", "push", otherSHA, "", []string{"LICENSE", "NOTICE", ".gitignore", ".gitattributes"}, false, false},
		{"PR", "pull_request", otherSHA, "", []string{"web/test.ts"}, false, true},
		{"renamed into web", "push", otherSHA, "", []string{"internal/x.go", "web/x.txt"}, true, true},
		{"Go under docs", "push", otherSHA, "", []string{"docs/demo.go"}, true, false},
		{"nested module", "push", otherSHA, "", []string{"web/go.mod", "web/go.sum"}, true, true},
		{"scripts", "push", otherSHA, "", []string{"scripts/readme.md"}, true, true},
		{"workflow", "push", otherSHA, "", []string{".github/workflows/readme.md"}, true, true},
		{"other path", "push", otherSHA, "", []string{"static/asset"}, true, false},
		{"manual", "workflow_dispatch", otherSHA, "", []string{"README.md"}, true, true},
		{"first push", "push", strings.Repeat("0", 40), "", []string{"README.md"}, true, true},
		{"unavailable base", "push", otherSHA, "STUB_INVALID=1", []string{"README.md"}, true, true},
		{"diff failed", "push", otherSHA, "STUB_DIFF_FAIL=1", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", append([]string{"-c", "scope_files=(\"$@\")\n" + imageScopeStubs + script, "scope"}, tc.files...)...)
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GITHUB_OUTPUT=result", "GITHUB_SHA=" + runSHA, "RUNNER_TEMP=" + cmd.Dir,
				"STUB_BEFORE=" + tc.base, "BASE=" + tc.base, "GITHUB_EVENT_NAME=" + tc.event}
			if tc.stub != "" {
				cmd.Env = append(cmd.Env, tc.stub)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("scope: %v\n%s", err, out)
			}
			data, err := os.ReadFile(filepath.Join(cmd.Dir, "result"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Fields(string(data))
			for _, want := range []string{fmt.Sprintf("run_go_race=%t", tc.wantRace), fmt.Sprintf("run_web_static=%t", tc.wantWeb)} {
				if !slices.Contains(lines, want) {
					t.Errorf("missing %s in %s", want, data)
				}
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
	requireWorkflowBash(t)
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
			if tc.wantCreates == 2 {
				const image = "ghcr.io/example/moxia"
				for tag, digest := range map[string]string{"future": debianDigest, "future-debian": debianDigest, "future-alpine": alpineDigest} {
					matched := false
					for _, line := range strings.Split(out, "\n") {
						if strings.Contains(line, "--tag "+image+":"+tag+" ") && strings.HasSuffix(line, image+"@"+digest) {
							matched = true
						}
					}
					if !matched {
						t.Errorf("%s 未按对应 digest 发布: %s", tag, out)
					}
				}
			}
		})
	}
}
