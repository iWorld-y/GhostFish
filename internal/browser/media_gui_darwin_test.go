//go:build darwin && gui

package browser

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// makeSilentWAV 生成 10 秒 44.1kHz 16-bit 单声道静音 WAV，避免测试时发出真实声音。
func makeSilentWAV(seconds int) []byte {
	const sampleRate = 44100
	dataLen := sampleRate * 2 * seconds
	buf := make([]byte, 44+dataLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataLen))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1) // mono
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataLen))
	return buf
}

// 验证 macOS 原生 WKWebView 媒体暂停：播放中的标签进度停止且锁定期间无法被脚本恢复；
// 原本已暂停的标签解锁后不会自动播放。
func TestNativeWebViewMediaPauseOnLock(t *testing.T) {
	if os.Getenv("GHOSTFISH_GUI") == "" {
		t.Skip("设置 GHOSTFISH_GUI=1 才运行原生 WebKit 媒体测试")
	}

	wav := makeSilentWAV(10)
	modTime := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/silence.wav":
			w.Header().Set("Content-Type", "audio/wav")
			http.ServeContent(w, r, "silence.wav", modTime, bytes.NewReader(wav))
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprint(w, `<!doctype html><html><body><audio id="a" src="/silence.wav" preload="auto" muted loop></audio></body></html>`)
		}
	}))
	defer srv.Close()

	a := &Browser{media: defaultMediaController()}
	a.win = mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish media lock test", Hidden: true, Width: 360, Height: 240,
		Content: ui.View(a.View),
	})
	defer a.win.Close()

	createLoaded := func() *mygo.WebView {
		v, err := a.win.NewWebView(mygo.WebViewOptions{Page: mygo.PageOptions{
			Session:  mygo.NewEphemeralSession(),
			Autoplay: mygo.AutoplayAllow,
		}})
		if err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{}, 1)
		v.Page().OnDidFinishLoad(func() {
			select {
			case ready <- struct{}{}:
			default:
			}
		})
		mygo.RunOnMain(func() {
			a.tabs.add(v)
		})
		if err := v.Page().LoadURL(srv.URL + "/"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ready:
		case <-time.After(10 * time.Second):
			t.Fatal("加载本地媒体测试页超时")
		}
		return v
	}

	playingView := createLoaded()
	defer playingView.Destroy()
	pausedView := createLoaded()
	defer pausedView.Destroy()

	// 启动第一个标签（此时已切到第二个标签，第一个标签在后台）播放静音音频，第二个标签保持暂停。
	if _, err := playingView.Page().Eval(`(function(){ document.getElementById('a').play(); return true; })()`); err != nil {
		t.Fatalf("启动播放失败：%v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var beforeLock float64
	for time.Now().Before(deadline) {
		val, err := mygo.EvalAs[float64](playingView.Page(), `document.getElementById('a').currentTime`)
		if err == nil && val > 0.15 {
			beforeLock = val
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if beforeLock <= 0.15 {
		t.Fatalf("播放标签未进入播放状态：currentTime=%v", beforeLock)
	}

	// 执行锁定：所有标签原生暂停并挂起媒体播放（需在主线程调用 AppKit/WebKit）。
	doneLock := make(chan struct{})
	mygo.RunOnMain(func() {
		a.LockSession()
		close(doneLock)
	})
	<-doneLock
	time.Sleep(150 * time.Millisecond)

	t1, err := mygo.EvalAs[float64](playingView.Page(), `document.getElementById('a').currentTime`)
	if err != nil {
		t.Fatal(err)
	}
	// 锁定期间即便网页脚本尝试重新 play()，进度也必须停止。
	_, _ = playingView.Page().Eval(`(function(){ document.getElementById('a').play(); return true; })()`)
	time.Sleep(350 * time.Millisecond)
	t2, err := mygo.EvalAs[float64](playingView.Page(), `document.getElementById('a').currentTime`)
	if err != nil {
		t.Fatal(err)
	}
	if t2-t1 > 0.05 {
		t.Fatalf("锁定期间媒体进度仍在推进：t1=%v t2=%v", t1, t2)
	}

	// 解锁：解除挂起限制；原本暂停的标签不得自动播放，用户/页面重新 play() 应可恢复。
	doneUnlock := make(chan struct{})
	mygo.RunOnMain(func() {
		a.UnlockSession()
		close(doneUnlock)
	})
	<-doneUnlock
	time.Sleep(250 * time.Millisecond)
	stillPaused, err := mygo.EvalAs[bool](pausedView.Page(), `document.getElementById('a').paused`)
	if err != nil {
		t.Fatal(err)
	}
	if !stillPaused {
		t.Fatal("原本已暂停的标签解锁后不应自动播放")
	}
	pausedTime, err := mygo.EvalAs[float64](pausedView.Page(), `document.getElementById('a').currentTime`)
	if err != nil {
		t.Fatal(err)
	}
	if pausedTime > 0.05 {
		t.Fatalf("原本暂停的标签解锁后发生了播放：currentTime=%v", pausedTime)
	}

	// 验证解除挂起后可以正常再次播放。
	_, _ = playingView.Page().Eval(`(function(){ document.getElementById('a').play(); return true; })()`)
	resumed := false
	resumeDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(resumeDeadline) {
		t3, err := mygo.EvalAs[float64](playingView.Page(), `document.getElementById('a').currentTime`)
		if err == nil && t3 > t2+0.15 {
			resumed = true
			break
		}
		time.Sleep(80 * time.Millisecond)
	}
	if !resumed {
		t.Fatalf("解锁后媒体挂起未正确解除，重新播放未推进：t2=%v", t2)
	}
}
