package mail

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// ProblemReportedType is the Notification type (and e-mail template key)
// that tells an app's owner team leaders how many new problem reports came
// in (docs/problem-reports.md#team-notices).
const ProblemReportedType = "app.problem-reported"

const kindProblemReported = "problem_reported"

// ProblemReport holds just the fields app.problem-reported needs: no report
// text, no reporter, no report id.
type ProblemReport struct {
	Leaders  []uuid.UUID
	AppName  string
	Count    int
	PanelURL string
}

// ProblemReported sends one notice to the leaders under key, the same on
// every try of it.
func (s *SkyNotify) ProblemReported(ctx context.Context, key string, r ProblemReport) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.noBaseURL() || s.URLMissing || s.HTTP == nil || s.Tokens == nil {
		return ErrTemplateUnconfigured
	}
	if len(r.Leaders) == 0 || r.AppName == "" || r.Count < 1 || strings.TrimSpace(r.PanelURL) == "" || key == "" {
		return &SendError{Status: http.StatusBadRequest}
	}
	// As app.problem-answered: the required type's channels stay e-mail and
	// inbox whatever the type's defaults later become.
	channels := []string{"email", "inbox"}
	recipients := make([]NotificationRecipient, 0, len(r.Leaders))
	for _, sub := range r.Leaders {
		if sub == uuid.Nil {
			return &SendError{Status: http.StatusBadRequest}
		}
		recipients = append(recipients, NotificationRecipient{Sub: sub, AllowedChannels: &channels})
	}
	return s.notify(ctx, kindProblemReported, key, Notification{
		Type:       ProblemReportedType,
		Recipients: recipients,
		Variables:  map[string]any{"AppName": r.AppName, "Count": r.Count, "PanelUrl": r.PanelURL},
	})
}
