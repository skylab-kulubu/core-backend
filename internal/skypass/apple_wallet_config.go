package skypass

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/skylab-kulubu/core-backend/internal/applewallet"
)

// The settings of SkyPass in Apple Wallet (docs/skypass-apple-wallet.md).
// Off unless SKYPASS_APPLE_WALLET_ENABLED is true; then every setting must
// be right or core does not start. Errors name a variable, never a value.
const (
	AppleWalletEnabledEnv     = "SKYPASS_APPLE_WALLET_ENABLED"
	AppleWalletPassTypeIDEnv  = "SKYPASS_APPLE_WALLET_PASS_TYPE_ID"
	AppleWalletTeamIDEnv      = "SKYPASS_APPLE_WALLET_TEAM_ID"
	AppleWalletCertificateEnv = "SKYPASS_APPLE_WALLET_CERTIFICATE"
	AppleWalletPrivateKeyEnv  = "SKYPASS_APPLE_WALLET_PRIVATE_KEY"
	AppleWalletWWDREnv        = "SKYPASS_APPLE_WALLET_WWDR_CERTIFICATE"
)

// AppleWalletConfig is the Pass Type ID core signs passes as.
type AppleWalletConfig struct {
	Enabled bool
	// PassTypeID is the club's Pass Type ID (pass.com.…).
	PassTypeID string
	// TeamID is the Apple developer team the Pass Type ID belongs to.
	TeamID      string
	Credentials applewallet.Credentials
}

var (
	passTypeIDPattern = regexp.MustCompile(`^pass\.[A-Za-z0-9.-]{1,200}$`)
	appleTeamPattern  = regexp.MustCompile(`^[A-Z0-9]{10}$`)
)

// AppleWalletConfigFromEnv reads the settings. Unset or false: off, and
// nothing else is read. A certificate that expired is not an error: core
// still starts, reads the passes already on phones and issues no new one
// (AppleWallet.canIssue).
func AppleWalletConfigFromEnv(getenv func(string) string) (AppleWalletConfig, error) {
	switch strings.TrimSpace(getenv(AppleWalletEnabledEnv)) {
	case "", "false":
		return AppleWalletConfig{}, nil
	case "true":
	default:
		return AppleWalletConfig{}, fmt.Errorf("%s must be true or false", AppleWalletEnabledEnv)
	}
	var missing []string
	for _, name := range []string{AppleWalletPassTypeIDEnv, AppleWalletTeamIDEnv, AppleWalletCertificateEnv, AppleWalletPrivateKeyEnv, AppleWalletWWDREnv} {
		if strings.TrimSpace(getenv(name)) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return AppleWalletConfig{}, fmt.Errorf("%s required with %s=true", strings.Join(missing, ", "), AppleWalletEnabledEnv)
	}
	config := AppleWalletConfig{
		Enabled:    true,
		PassTypeID: strings.TrimSpace(getenv(AppleWalletPassTypeIDEnv)),
		TeamID:     strings.TrimSpace(getenv(AppleWalletTeamIDEnv)),
	}
	if !passTypeIDPattern.MatchString(config.PassTypeID) {
		return AppleWalletConfig{}, fmt.Errorf("%s must be a Pass Type ID (pass.…)", AppleWalletPassTypeIDEnv)
	}
	if !appleTeamPattern.MatchString(config.TeamID) {
		return AppleWalletConfig{}, fmt.Errorf("%s must be the team's 10 characters", AppleWalletTeamIDEnv)
	}
	cert, err := applewallet.ParseCertificate(getenv(AppleWalletCertificateEnv))
	if err != nil {
		return AppleWalletConfig{}, fmt.Errorf("%s %w", AppleWalletCertificateEnv, err)
	}
	key, err := applewallet.ParsePrivateKey(getenv(AppleWalletPrivateKeyEnv))
	if err != nil {
		return AppleWalletConfig{}, fmt.Errorf("%s %w", AppleWalletPrivateKeyEnv, err)
	}
	wwdr, err := applewallet.ParseCertificate(getenv(AppleWalletWWDREnv))
	if err != nil {
		return AppleWalletConfig{}, fmt.Errorf("%s %w", AppleWalletWWDREnv, err)
	}
	switch {
	case !key.PublicKey.Equal(cert.PublicKey):
		return AppleWalletConfig{}, fmt.Errorf("%s is not the private key of %s", AppleWalletPrivateKeyEnv, AppleWalletCertificateEnv)
	case !applewallet.IssuedFor(cert, config.PassTypeID):
		return AppleWalletConfig{}, fmt.Errorf("%s was not issued for %s", AppleWalletCertificateEnv, AppleWalletPassTypeIDEnv)
	case !applewallet.IssuedToTeam(cert, config.TeamID):
		return AppleWalletConfig{}, fmt.Errorf("%s was not issued to %s", AppleWalletCertificateEnv, AppleWalletTeamIDEnv)
	case cert.CheckSignatureFrom(wwdr) != nil:
		return AppleWalletConfig{}, fmt.Errorf("%s did not issue %s", AppleWalletWWDREnv, AppleWalletCertificateEnv)
	}
	config.Credentials = applewallet.Credentials{Certificate: cert, PrivateKey: key, Intermediate: wwdr}
	return config, nil
}
