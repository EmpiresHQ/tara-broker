package perearst24

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/EmpiresHQ/tara-broker/authn"
	"github.com/EmpiresHQ/tara-broker/providers/dokobit"
)

const (
	// bindingKey is the stable binding key of the verified headless classic
	// Smart-ID push (contracts section 6). The embedded widget binding stays
	// unavailable until its own evidence lands in E22-T9.
	bindingKey = "dokobit-headless"
	// dokobitIssuer is the only issuer the portal config may name.
	dokobitIssuer = "https://id.dokobit.com"

	configRoute     = "config"
	mintRoute       = "dokobit-mint"
	finishRoute     = "dokobit-finish"
	cardFinishRoute = "dokobit-card-finish"

	returnField = "dokobitReturnToken"
	loginLocale = "et"

	mintPath   = "/api/dokobit-session"
	finishPath = "/api/login/dokobit"
)

// Fixed failures of the portal's config gate. No message carries a portal
// value, URL, token or personal code.
var (
	errLoginConfig     = errors.New("perearst24: the portal config cannot be checked")
	errDokobitDisabled = errors.New("perearst24: Dokobit login is not enabled")
	errWrongIssuer     = errors.New("perearst24: the portal names a different Dokobit issuer")
)

// loginBinding returns the portal's verified headless Dokobit binding
// (contracts section 6, binding key dokobit-headless): classic Smart-ID with
// the stored personal code and the local ID card, plain HTTP on the attempt's
// jar, no browser and no widget. The embedded widget stays unavailable until
// its evidence lands in E22-T9. Prepare validates the portal config (feature
// enabled, exact issuer) and mints on the attempt jar; Smart-ID finalizes
// status-only on that jar, while the card uses its own checked finish route.
func (s *Service) loginBinding() authn.Binding {
	b := dokobit.Headless(bindingKey, dokobit.Portal{
		Mint:        mintRoute,
		Finish:      finishRoute,
		CardFinish:  cardFinishRoute,
		Origin:      s.origin,
		ReturnField: returnField,
		Locale:      loginLocale,
		// Classic Smart-ID and the local ID card are measured for this tenant.
		// QR and Mobile-ID stay absent.
		Methods: []authn.Method{authn.MethodSmartIDCode, authn.MethodIDCard},
		Check:   s.checkLoginConfig,
	})
	b.Routes = []authn.Route{
		{Key: configRoute, Method: http.MethodGet, Path: configPath},
		{Key: mintRoute, Method: http.MethodPost, Path: mintPath},
		{Key: finishRoute, Method: http.MethodPost, Path: finishPath},
		{Key: cardFinishRoute, Method: http.MethodPost, Path: finishPath, Require200: true},
	}
	return b
}

// checkLoginConfig validates GET /api/config in Prepare before the mint: the
// Dokobit feature must be enabled and the issuer must be exactly the measured
// https://id.dokobit.com. A missing or malformed field refuses the attempt.
func (s *Service) checkLoginConfig(ctx context.Context, pio authn.PortalIO) error {
	if ctx == nil {
		return errLoginConfig
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if pio == nil {
		return errLoginConfig
	}
	if !validPortalOrigin(s.origin) {
		return errWrongPortalHost
	}
	var raw json.RawMessage
	if err := pio.JSON(ctx, configRoute, nil, &raw); err != nil {
		return err
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		return err
	}
	if !cfg.featurePresent || !cfg.featureEnabled {
		return errDokobitDisabled
	}
	if !cfg.dokobitAPIPathPresent || cfg.dokobitAPIPath != dokobitIssuer {
		return errWrongIssuer
	}
	return nil
}
