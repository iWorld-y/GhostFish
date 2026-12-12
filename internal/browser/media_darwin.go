//go:build darwin

package browser

import (
	"github.com/ebitengine/purego/objc"
	"github.com/egoist/mygo"
)

var (
	selContentView             = objc.RegisterName("contentView")
	selSubviews                = objc.RegisterName("subviews")
	selCount                   = objc.RegisterName("count")
	selObjectAtIndex           = objc.RegisterName("objectAtIndex:")
	selIsKindOfClass           = objc.RegisterName("isKindOfClass:")
	selRespondsToSelector      = objc.RegisterName("respondsToSelector:")
	selPauseAllMediaPlayback   = objc.RegisterName("pauseAllMediaPlaybackWithCompletionHandler:")
	selSetAllMediaPlaybackSusp = objc.RegisterName("setAllMediaPlaybackSuspended:completionHandler:")
)

type darwinMediaController struct{}

func defaultMediaController() mediaController {
	return darwinMediaController{}
}

// PauseAll 使用 macOS 12+ WKWebView 原生媒体控制暂停并挂起窗口内所有标签页的音视频。
// 先调用 pauseAllMediaPlayback 再调用 setAllMediaPlaybackSuspended:YES，
// 确保锁定期间不会继续播放或被网页脚本恢复，且解锁时不会强制播放原本已暂停的媒体。
func (darwinMediaController) PauseAll(win *mygo.Window) {
	for _, webView := range collectWindowWebViews(win) {
		if objc.Send[bool](webView, selRespondsToSelector, selPauseAllMediaPlayback) {
			webView.Send(selPauseAllMediaPlayback, uintptr(0))
		}
		if objc.Send[bool](webView, selRespondsToSelector, selSetAllMediaPlaybackSusp) {
			webView.Send(selSetAllMediaPlaybackSusp, uintptr(1), uintptr(0))
		}
	}
}

// ResumeAll 解除窗口内所有 WKWebView 的媒体挂起限制，不强制恢复原本暂停的音视频。
func (darwinMediaController) ResumeAll(win *mygo.Window) {
	for _, webView := range collectWindowWebViews(win) {
		if objc.Send[bool](webView, selRespondsToSelector, selSetAllMediaPlaybackSusp) {
			webView.Send(selSetAllMediaPlaybackSusp, uintptr(0), uintptr(0))
		}
	}
}

// collectWindowWebViews 遍历 NSWindow 的视图层级，找出全部标签页（含隐藏标签）的 WKWebView。
func collectWindowWebViews(win *mygo.Window) []objc.ID {
	if win == nil {
		return nil
	}
	nsWin := objc.ID(win.NativeHandle())
	if nsWin == 0 {
		return nil
	}
	wkClass := objc.GetClass("WKWebView")
	if wkClass == 0 {
		return nil
	}
	content := nsWin.Send(selContentView)
	if content == 0 {
		return nil
	}
	var result []objc.ID
	walkSubviews(content, objc.ID(wkClass), &result)
	return result
}

func walkSubviews(view, wkClass objc.ID, out *[]objc.ID) {
	if view == 0 {
		return
	}
	if objc.Send[bool](view, selIsKindOfClass, wkClass) {
		*out = append(*out, view)
		return
	}
	subviews := view.Send(selSubviews)
	if subviews == 0 {
		return
	}
	count := objc.Send[uint64](subviews, selCount)
	for i := uint64(0); i < count; i++ {
		child := subviews.Send(selObjectAtIndex, uintptr(i))
		walkSubviews(child, wkClass, out)
	}
}
