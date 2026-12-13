package script

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// 版本校验必须拒绝格式错误和版本不一致的标签，手动触发不能启用发布。
func TestReleaseMetadata(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("发布脚本依赖 POSIX shell，在 macOS 和 Linux 运行")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, version, event, ref string
		ok, release               bool
	}{
		{"合法标签", "2", "push", "refs/tags/v2", true, true},
		{"大版本号", "10086", "push", "refs/tags/v10086", true, true},
		{"零版本", "0", "push", "refs/tags/v0", false, false},
		{"前导零", "02", "push", "refs/tags/v02", false, false},
		{"负数", "-2", "workflow_dispatch", "refs/heads/master", false, false},
		{"旧标签格式", "2", "push", "refs/tags/v2.0.0", false, false},
		{"版本不一致", "2", "push", "refs/tags/v3", false, false},
		{"非法标签", "2", "push", "refs/tags/v2-beta", false, false},
		{"旧版本格式", "1.2.3", "workflow_dispatch", "refs/heads/main", false, false},
		{"手动构建", "2", "workflow_dispatch", "refs/heads/main", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			config, _ := json.Marshal(map[string]string{"version": tt.version})
			if err := os.WriteFile(filepath.Join(dir, "mygo.json"), config, 0o600); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "output")
			cmd := exec.Command("bash", filepath.Join(root, "release_metadata.sh"))
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GITHUB_EVENT_NAME="+tt.event, "GITHUB_REF="+tt.ref, "GITHUB_OUTPUT="+output)
			log, err := cmd.CombinedOutput()
			if (err == nil) != tt.ok {
				t.Fatalf("校验结果与预期不符：%v %s", err, log)
			}
			if tt.ok {
				data, err := os.ReadFile(output)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), "is_release=true") != tt.release {
					t.Fatalf("发布标志错误：%s", data)
				}
			}
		})
	}
}

// 模拟 GitHub 响应，确保冲突、权限错误和资产缺失都不会公开 Release。
func TestPublishReleaseSafety(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("模拟可执行脚本依赖 POSIX shell，在 macOS 和 Linux 运行")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		scenario string
		ok, edit bool
	}{
		{"success", true, true},
		{"exists", false, false},
		{"existing-draft", false, false},
		{"forbidden", false, false},
		{"network", false, false},
		{"create-fails", false, false},
		{"missing-asset", false, false},
	} {
		t.Run(tt.scenario, func(t *testing.T) {
			dir := t.TempDir()
			assetsDir := filepath.Join(dir, "assets")
			if err := os.Mkdir(assetsDir, 0o700); err != nil {
				t.Fatal(err)
			}
			names := []string{"GhostFish-2-arm64.dmg", "GhostFish-2-amd64.dmg", "ghostfish-linux-amd64", "ghostfish-windows-amd64.exe"}
			assets := make([]map[string]string, 0, len(names))
			for _, name := range names {
				if err := os.WriteFile(filepath.Join(assetsDir, name), []byte("asset"), 0o600); err != nil {
					t.Fatal(err)
				}
				assets = append(assets, map[string]string{"name": name, "state": "uploaded"})
			}
			if tt.scenario == "missing-asset" {
				assets = assets[:len(assets)-1]
			}
			body, _ := json.Marshal([]any{[]any{map[string]any{"tag_name": "v2", "draft": true, "assets": assets}}})
			response := filepath.Join(dir, "response")
			if err := os.WriteFile(response, body, 0o600); err != nil {
				t.Fatal(err)
			}
			fakeGH := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$FAKE_LOG"
if [[ "$1" == api ]]; then
  if [[ -f "$FAKE_CREATED" ]]; then cat "$FAKE_RESPONSE"; exit 0; fi
  case "$FAKE_SCENARIO" in
    exists) printf '[[{"tag_name":"v2","draft":false}]]'; exit 0 ;;
    existing-draft) printf '[[{"tag_name":"v2","draft":true}]]'; exit 0 ;;
    forbidden|network) exit 1 ;;
    *) printf '[[]]'; exit 0 ;;
  esac
fi
if [[ "$1" == release && "$2" == create ]]; then
  touch "$FAKE_CREATED"
  if [[ "$FAKE_SCENARIO" == create-fails ]]; then exit 1; fi
  exit
fi
if [[ "$1" == release && "$2" == edit ]]; then exit 0; fi
exit 1
`
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fakeGH), 0o700); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(dir, "calls")
			cmd := exec.Command("bash", filepath.Join(root, "publish_release.sh"), assetsDir, "2", "v2")
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GITHUB_REPOSITORY=owner/repo", "FAKE_SCENARIO="+tt.scenario, "FAKE_RESPONSE="+response, "FAKE_LOG="+logPath, "FAKE_CREATED="+filepath.Join(dir, "created"))
			out, err := cmd.CombinedOutput()
			if (err == nil) != tt.ok {
				t.Fatalf("发布结果与预期不符：%v %s", err, out)
			}
			calls, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(calls), "release edit") != tt.edit {
				t.Fatalf("公开操作与预期不符：%s", calls)
			}
			if tt.scenario == "create-fails" {
				if _, err := os.Stat(filepath.Join(dir, "created")); err != nil {
					t.Fatal("模拟上传失败前应已创建草稿")
				}
			}
			if (tt.scenario == "exists" || tt.scenario == "existing-draft" || tt.scenario == "forbidden" || tt.scenario == "network") && strings.Contains(string(calls), "release create") {
				t.Fatalf("冲突或权限错误时不应创建 Release：%s", calls)
			}
		})
	}
}

func TestVerifyMacOSDMGMinimumSystemVersion(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("verify_macos_dmg.sh 依赖 macOS PlistBuddy")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	writeBundle := func(t *testing.T, bundleDir, minSystemVersion string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(bundleDir, "Contents", "MacOS"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(bundleDir, "Contents", "Resources"), 0o755); err != nil {
			t.Fatal(err)
		}
		exe := "#!/usr/bin/env bash\nif [[ \"${1:-}\" == \"-version\" ]]; then echo 'ghostfish v7'; exit 0; fi\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bundleDir, "Contents", "MacOS", "GhostFish"), []byte(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundleDir, "Contents", "Resources", "AppIcon.icns"), []byte("icns"), 0o644); err != nil {
			t.Fatal(err)
		}
		minEntry := ""
		if minSystemVersion != "" {
			minEntry = "\n\t<key>LSMinimumSystemVersion</key>\n\t<string>" + minSystemVersion + "</string>"
		}
		plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleIdentifier</key>
	<string>io.github.iworld-y.ghostfish</string>
	<key>CFBundleShortVersionString</key>
	<string>7</string>` + minEntry + `
	<key>LSUIElement</key>
	<true/>
</dict>
</plist>
`
		if err := os.WriteFile(filepath.Join(bundleDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		name      string
		distMin   string
		dmgAppMin string
		wantOK    bool
	}{
		{name: "dist和dmg均为13.0", distMin: "13.0", dmgAppMin: "13.0", wantOK: true},
		{name: "dist仍为12.0", distMin: "12.0", dmgAppMin: "13.0", wantOK: false},
		{name: "dist缺失最低版本", distMin: "", dmgAppMin: "13.0", wantOK: false},
		{name: "dmg内应用仍为12.0", distMin: "13.0", dmgAppMin: "12.0", wantOK: false},
		{name: "dmg内应用缺失最低版本", distMin: "13.0", dmgAppMin: "", wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workDir := t.TempDir()
			binDir := filepath.Join(workDir, "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			distDir := filepath.Join(workDir, "dist", "darwin-arm64")
			writeBundle(t, filepath.Join(distDir, "GhostFish.app"), tc.distMin)
			dmgPayload := filepath.Join(workDir, "dmg-payload")
			writeBundle(t, filepath.Join(dmgPayload, "GhostFish.app"), tc.dmgAppMin)
			if err := os.Symlink("/Applications", filepath.Join(dmgPayload, "Applications")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(distDir, "ghostfish-7-arm64.dmg"), []byte("dmg"), 0o644); err != nil {
				t.Fatal(err)
			}

			fakeLipo := "#!/usr/bin/env bash\necho arm64\n"
			fakeCodesign := "#!/usr/bin/env bash\nexit 0\n"
			fakeHdiutil := `#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  verify|detach) exit 0 ;;
  attach)
    mount=""
    while [[ $# -gt 0 ]]; do
      if [[ "$1" == "-mountpoint" ]]; then mount="$2"; shift 2; continue; fi
      shift
    done
    cp -R "$FAKE_DMG_PAYLOAD/." "$mount/"
    exit 0
    ;;
esac
exit 1
`
			if err := os.WriteFile(filepath.Join(binDir, "lipo"), []byte(fakeLipo), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(binDir, "codesign"), []byte(fakeCodesign), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(binDir, "hdiutil"), []byte(fakeHdiutil), 0o755); err != nil {
				t.Fatal(err)
			}

			tmpDir := filepath.Join(workDir, "tmp")
			if err := os.MkdirAll(tmpDir, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join(root, "verify_macos_dmg.sh"), "7", "arm64")
			cmd.Dir = workDir
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TMPDIR="+tmpDir,
				"FAKE_DMG_PAYLOAD="+dmgPayload,
			)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Fatalf("verify_macos_dmg.sh 结果与预期不符 (wantOK=%v): err=%v output=%s", tc.wantOK, err, out)
			}
		})
	}
}

func TestMyGoVersionAndMinSystemConsistency(t *testing.T) {
	repoRoot := filepath.Dir(mustGetwd(t))
	goMod, err := os.ReadFile(filepath.Join(repoRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	var mygoVersion string
	for _, line := range strings.Split(string(goMod), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "github.com/egoist/mygo" {
			mygoVersion = fields[1]
			break
		}
	}
	if mygoVersion == "" {
		t.Fatal("go.mod 中未找到 github.com/egoist/mygo 版本")
	}
	expectedTool := "github.com/egoist/mygo/cmd/mygo@" + mygoVersion
	for _, rel := range []string{".github/workflows/release.yml", "README.md"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, expectedTool) {
			t.Fatalf("%s 未固定打包工具版本 %s", rel, expectedTool)
		}
		if strings.Contains(text, "github.com/egoist/mygo/cmd/mygo@latest") {
			t.Fatalf("%s 不得使用 @latest", rel)
		}
	}
	mygoJSON, err := os.ReadFile(filepath.Join(repoRoot, "mygo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		MacOS struct {
			MinimumSystemVersion string `json:"minimumSystemVersion"`
		} `json:"macos"`
	}
	if err := json.Unmarshal(mygoJSON, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MacOS.MinimumSystemVersion != "13.0" {
		t.Fatalf("mygo.json minimumSystemVersion = %q, want 13.0", cfg.MacOS.MinimumSystemVersion)
	}
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
