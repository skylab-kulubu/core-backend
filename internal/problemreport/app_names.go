package problemreport

import (
	"errors"
	"fmt"
)

// appNames are the names the notices show, one for every app of
// config/problem-report-apps.json. A notice mailer refuses a register with
// an app missing here: its every notice would be skipped.
var appNames = map[string]string{"skyapp": "SkyApp"}

// checkAppNames names the first app of the register without a name.
func checkAppNames(apps []string) error {
	if len(apps) == 0 {
		return errors.New("no app register")
	}
	for _, app := range apps {
		if appNames[app] == "" {
			return fmt.Errorf("app %q has no name for its notices (problemreport.appNames)", app)
		}
	}
	return nil
}
