package setupflow

import (
	"context"
	"testing"

	"github.com/awtrix-weather/tc002-tool/internal/installer"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
)

// A change to the web updater alone can be previewed offline.
func TestGuidedWebUpdateOffSurvivesWizard(t *testing.T) {
	selection := installer.Selection{AwtrixWebUpdate: installer.AwtrixWebUpdateOff}
	rec := runlog.New(runlog.Options{})
	sel, preview, err := (Deps{}).Guided(context.Background(), rec, offlineAnswers{}, selection, nil, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if sel.AwtrixWebUpdate != installer.AwtrixWebUpdateOff || preview.Selection.AwtrixWebUpdate != sel.AwtrixWebUpdate {
		t.Fatal("explicit disable was lost during guided selection")
	}
	if len(preview.Destinations) == 0 || preview.DownloadBytes != 0 {
		t.Fatal("expected an offline settings change in the USB preview")
	}
}

type offlineAnswers struct{}

func (offlineAnswers) Ask(_ context.Context, q installer.Question) (string, error) {
	if q.ID == installer.QuestionToolbox {
		return string(installer.ToolboxNeither), nil
	}
	return q.Default, nil
}

func (offlineAnswers) AskText(_ context.Context, q installer.TextQuestion) (installer.Secret, error) {
	return installer.NewSecret([]byte(q.Default)), nil
}
