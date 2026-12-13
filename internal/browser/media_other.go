//go:build !darwin

package browser

import "github.com/egoist/mygo"

type noopMediaController struct{}

func defaultMediaController() mediaController {
	return noopMediaController{}
}

func (noopMediaController) PauseAll(*mygo.Window)  {}
func (noopMediaController) ResumeAll(*mygo.Window) {}
