package main

import (
	"context"

	"github.com/JayaSuryaOolio/conveyor/internal/ui"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// newApp returns the bound app shown in the Wails window; all behaviour lives in internal/ui.
// getCtx returns Wails' context, which exists only once OnStartup has run.
func newApp(getCtx func() context.Context) *ui.App {
	return ui.NewApp(ui.Host{
		Emit: func(event string, data ...any) { runtime.EventsEmit(getCtx(), event, data...) },
		Raise: func() {
			runtime.WindowUnminimise(getCtx())
			runtime.WindowShow(getCtx())
		},
		Message: func(msg string, question bool) (bool, error) {
			if !question {
				_, err := runtime.MessageDialog(getCtx(), runtime.MessageDialogOptions{Type: runtime.ErrorDialog, Title: "Conveyor", Message: msg})
				return false, err
			}
			r, err := runtime.MessageDialog(getCtx(), runtime.MessageDialogOptions{Type: runtime.QuestionDialog, Title: "Conveyor", Message: msg,
				Buttons: []string{"Yes", "No"}, DefaultButton: "No", CancelButton: "No"}) // darwin returns "" without explicit Buttons
			return r == "Yes", err
		},
		SaveFile: func(title, name string) (string, error) {
			return runtime.SaveFileDialog(getCtx(), runtime.SaveDialogOptions{Title: title, DefaultFilename: name})
		},
		OpenFile: func(title string) (string, error) {
			return runtime.OpenFileDialog(getCtx(), runtime.OpenDialogOptions{Title: title, Filters: []runtime.FileFilter{{DisplayName: "JSON", Pattern: "*.json"}}})
		},
	})
}
