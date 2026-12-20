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

	configRoute = "config"
	mintRoute   = "dokobit-mint"
	finishRoute = "dokobit-finish"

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

// loginBinding returns the portal's verified headless classic Smart-ID
// binding (contracts section 6, binding key dokobit-headless): plain HTTP on
// the attempt's jar with the stored personal code, no browser and no widget.
// The embedded widget stays unavailable until its evidence lands in E22-T9.
// Prepare validates the portal config (feature enabled, exact issuer) and
// mints on the attempt jar; Finalize posts the exact return field and locale
// on that same jar.
func (s *Service) loginBinding() authn.Binding {
	b := dokobit.Headless(bindingKey, dokobit.Portal{
		Mint:        mintRoute,
		Finish:      finishRoute,
		ReturnField: returnField,
		Locale:      loginLocale,
		// Only the measured classic Smart-ID method may proceed. QR, Mobile-ID
		// and the card stay absent until measured for this tenant.
		Methods: []authn.Method{authn.MethodSmartIDCode},
		Check:   s.checkLoginConfig,
	})
	b.Routes = []authn.Route{
		{Key: configRoute, Method: http.MethodGet, Path: configPath},
		{Key: mintRoute, Method: http.MethodPost, Path: mintPath},
		{Key: finishRoute, Method: http.MethodPost, Path: finishPath},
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
