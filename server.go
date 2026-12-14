package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// =============================================================================
// CONSTANTS
// =============================================================================

const (
	sessionDuration          = 30 * 24 * time.Hour
	inviteExpiry             = 7 * 24 * time.Hour
	referralPointsPerInvite  = 10
	referralRedeemThreshold  = 100
	referralRedeemCents      = 1000
	npsMinLogins             = 10
	logoCacheMaxAge          = 604800
	pennyQuoteRateLimit      = 10 * time.Second
	maxImageBytes            = 5 * 1024 * 1024

	// Household invite guard: how many invite links one user may mint per day.
	inviteLinksPerInviterPerDay = 10
	inviteLinkWindow            = 24 * time.Hour
)

// loadDotEnv reads a .env file and sets any variables not already in the environment.
// Supports lines like KEY=value and export KEY=value. Skips comments and blanks.
func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return // no .env file is fine
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		// Only set if not already in environment (env takes precedence)
		if os.Getenv(key) == "" {
			os.Setenv(key, val)
		}
	}
}

// splitCSV splits a comma-separated list, trimming blanks and dropping empties.
func splitCSV(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadConfig() Config {
	loadDotEnv(".env")

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		databaseURL = "postgres://localhost:5432/pennyai?sslmode=disable"
	}
	npsInterval := 90
	if v := os.Getenv("NPS_INTERVAL_DAYS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			npsInterval = parsed
		}
	}
	testMode := os.Getenv("TEST_MODE") == "true"
	// TEST_MODE never sends email: a test server (the Playwright suite registers brands, which
	// mails a verify link) must not reach SendGrid, even with a real key in a developer's .env.
	sendGridKey := os.Getenv("SENDGRID_API_KEY")
	if testMode {
		sendGridKey = ""
	}

	return Config{
					AnthropicAPIKey:     os.Getenv("ANTHROPIC_API_KEY"),
			LogoDevToken:        os.Getenv("LOGODEV_TOKEN"),
		LogoDevSecret:       os.Getenv("LOGODEV_SECRET"),
		GooglePlacesAPIKey:  os.Getenv("GOOGLE_PLACES_API_KEY"),
		NPSIntervalDays:     npsInterval,
		Port:                port,
		DatabaseURL:         databaseURL,
		WebhookBaseURL:      os.Getenv("WEBHOOK_BASE_URL"), // e.g. "https://groflo.rallytasks.com"
		EmailWebhookSecret:  os.Getenv("EMAIL_WEBHOOK_SECRET"),
		VAPID:               vapidFromEnv(os.Getenv),
		AppBaseURL:          appBaseURL(os.Getenv),
		SecureCookies:       os.Getenv("RAILWAY_ENVIRONMENT_NAME") != "",
		TestMode:            testMode,
		BrandFundsRequired:  os.Getenv("BRAND_FUNDS_REQUIRED") == "1",
		SendGridAPIKey:      sendGridKey,
		BlueCartAPIKey:      os.Getenv("BLUECART_API_KEY"),
			GitHubPAT:           os.Getenv("GH_PAT"),
		GitHubRepo:          os.Getenv("GH_REPO"),
		StripeSecretKey:     os.Getenv("STRIPE_SECRET_KEY"),
		StripeWebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
		WattAPIKey:          os.Getenv("WATT_API_KEY"),
		AdminClerkUserIDs:   splitCSV(os.Getenv("ADMIN_CLERK_USER_IDS")),
		GeminiAPIKey:        os.Getenv("GEMINI_API_KEY"),
		OpenAIAPIKey:        os.Getenv("OPENAI_API_KEY"),
		ShopperCashoutEnabled: os.Getenv("SHOPPER_CASHOUT_ENABLED") == "1",
	}
}

// =============================================================================
// MAIN
// =============================================================================

type statusRecorder struct {
	http.ResponseWriter
	statusCode int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.statusCode = code
	r.ResponseWriter.WriteHeader(code)
}

// Flush implements http.Flusher by delegating to the underlying ResponseWriter.
// Required for SSE streaming through the logging middleware.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Content-Security-Policy, as two literal baselines. Extracted from the request
// handler so the Rally sign-in widening is testable — and so the test can assert
// byte-for-byte equality with these strings while the feature is off.
const (
	// Embed routes are framed by approved partner origins.
	cspEmbedBase = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src 'self'; frame-src 'self'; frame-ancestors 'self' https://vibeflourishing.com https://vibeflourishing-production.up.railway.app https://deck.groflo.io https://deck.thrift.ly https://localhost:5173"
	// Every other route.
	cspAppBase = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: https:; connect-src 'self' https://*.ingest.us.sentry.io https://us.i.posthog.com https://penny.rallytasks.com; frame-src 'self'; frame-ancestors 'self' https://penny.rallytasks.com; font-src 'self'"
)

// cspHeader returns the Content-Security-Policy for a path.
//
// Output is byte-identical to the historical literals unless BOTH
// CLERK_ENABLED=1 and CLERK_FRONTEND_API_ORIGIN are set — so this ships dark
// with the rest of Rally sign-in. When both are set, the Clerk Frontend API
// origin is added to script-src, connect-src and frame-src, and worker-src is
// allowed a blob (clerk-js runs a blob worker). Widening is strictly additive:
// no existing source is ever removed.
func cspHeader(path string) string {
	base := cspAppBase
	if strings.HasPrefix(path, "/embed") {
		base = cspEmbedBase
	}

	origin := strings.TrimSpace(os.Getenv("CLERK_FRONTEND_API_ORIGIN"))
	if !clerkIsEnabled() || origin == "" {
		return base
	}

	out := make([]string, 0, 10)
	for _, directive := range strings.Split(base, "; ") {
		name := strings.SplitN(directive, " ", 2)[0]
		switch name {
		case "script-src", "connect-src", "frame-src":
			directive += " " + origin
		}
		out = append(out, directive)
	}
	out = append(out, "worker-src 'self' blob:")
	return strings.Join(out, "; ")
}

// bootProblems decides, from config and environment alone, what must stop the
// server from starting (fatal) and what an operator should be told loudly
// (warnings). Pure, so it is unit-testable; main acts on the result.
func bootProblems(cfg Config, getenv func(string) string) (fatal []string, warnings []string) {
	// pennyai verifies Clerk session JWTs against the issuer's public JWKS and
	// never calls Clerk's Backend API. Holding a Clerk secret is itself the
	// misconfiguration, whether or not sign-in is enabled.
	for _, name := range []string{"CLERK_SECRET_KEY", "CLERK_WEBHOOK_SIGNING_SECRET"} {
		if strings.TrimSpace(getenv(name)) != "" {
			fatal = append(fatal, name+" is set. pennyai must never hold a Clerk secret; unset it and restart.")
		}
	}

	// The test-login route mints sessions for anyone. It must never exist on a
	// deployed service.
	if cfg.TestMode && getenv("RAILWAY_ENVIRONMENT_NAME") != "" {
		fatal = append(fatal, "TEST_MODE=true while RAILWAY_ENVIRONMENT_NAME is set. Test mode lets anyone sign in without credentials; unset TEST_MODE.")
	}

	clerkOn := getenv("CLERK_ENABLED") == "1"
	if clerkOn {
		if _, err := clerkConfigFrom(getenv); err != nil {
			fatal = append(fatal, "CLERK_ENABLED=1 but Clerk is misconfigured: "+err.Error())
		}
	} else if !cfg.TestMode {
		warnings = append(warnings, "CLERK_ENABLED is not 1 and TEST_MODE is off: nobody can sign in. Set CLERK_ENABLED=1 with CLERK_JWT_ISSUER and CLERK_AUTHORIZED_PARTIES.")
	}

	if cfg.EmailWebhookSecret == "" && !cfg.TestMode {
		warnings = append(warnings, "EMAIL_WEBHOOK_SECRET is empty: inbound email is rejected until it is set. Set EMAIL_WEBHOOK_SECRET and add ?secret=... to the SendGrid Inbound Parse URL.")
	}
	if cfg.StripeSecretKey != "" && cfg.StripeWebhookSecret == "" {
		warnings = append(warnings, "STRIPE_SECRET_KEY is set but STRIPE_WEBHOOK_SECRET is empty: deposits will be charged but never credited. Set STRIPE_WEBHOOK_SECRET.")
	}
	if problem := vapidFromEnv(getenv).problem; problem != "" {
		warnings = append(warnings, problem)
	}
	return fatal, warnings
}

const defaultAppBaseURL = "https://groflo.rallytasks.com"

// appBaseURL is the app's public address: APP_BASE_URL, else WEBHOOK_BASE_URL,
// else the default, without a trailing slash.
func appBaseURL(getenv func(string) string) string {
	for _, k := range []string{"APP_BASE_URL", "WEBHOOK_BASE_URL"} {
		if v := strings.TrimRight(strings.TrimSpace(getenv(k)), "/"); v != "" {
			return v
		}
	}
	return defaultAppBaseURL
}

// retiredAuthPaths are the sign-in endpoints that no longer exist. Each one
// answers 410 so a stale client sees a clear message instead of the SPA's
// index.html with a 200.
var retiredAuthPaths = []string{
	"/auth/send-code",
	"/auth/verify-code",
	"/auth/google",
	"/auth/email/register",
	"/auth/email/login",
	"/auth/email/forgot",
	"/auth/email/reset",
	"/auth/email/magic-link",
	"/auth/email/magic-verify",
	"/api/auth/link",
}

// retiredTextingPaths are the texting endpoints that no longer exist. Groflo
// does not use phone numbers. Each answers 410 for any method.
var retiredTextingPaths = []string{
	"/api/sms",
	"/api/me/sms-consent",
	"/api/penny.vcf",
}

// registerAuthRoutes registers every sign-in and session route on mux. main
// uses it, and tests use the same function, so the table of retired paths and
// the test-only route cannot drift from what the server serves.
func registerAuthRoutes(mux *http.ServeMux, s *Server) {
	for _, p := range retiredAuthPaths {
		mux.HandleFunc(p, handleRetiredAuth)
	}
	for _, p := range retiredTextingPaths {
		mux.HandleFunc(p, handleRetiredTexting)
	}
	// Rally sign-in (Clerk). Answers 404 unless CLERK_ENABLED=1.
	mux.HandleFunc("/auth/clerk/exchange", s.handleClerkExchange)
	mux.HandleFunc("/auth/logout", s.handleLogout)
	mux.HandleFunc("/auth/me", s.handleMe)
	mux.HandleFunc("/api/config", s.handleAPIConfig)
	// Registered ONLY in test mode: with TestMode off the path is not a route.
	if s.config.TestMode {
		mux.HandleFunc("/auth/test-login", s.handleTestLogin)
	}
}

func main() {
	cfg := loadConfig()

	// Boot decisions live in bootProblems so they are unit-testable. Fatal
	// problems refuse to boot, so a bad deploy fails its healthcheck instead of
	// failing at the first sign-in.
	fatal, warnings := bootProblems(cfg, os.Getenv)
	for _, w := range warnings {
		log.Printf("[boot] WARNING: %s", w)
	}
	if len(fatal) > 0 {
		log.Fatalf("Refusing to start:\n  - %s", strings.Join(fatal, "\n  - "))
	}

	// Sentry error monitoring — gracefully skipped if DSN not set
	if dsn := os.Getenv("SENTRY_DSN"); dsn != "" {
		if err := sentry.Init(sentry.ClientOptions{
			Dsn:              dsn,
			Environment:      os.Getenv("RAILWAY_ENVIRONMENT_NAME"),
			TracesSampleRate: 0.1,
		}); err != nil {
			log.Printf("[sentry] init failed: %v", err)
		} else {
			log.Println("[sentry] initialized")
			defer sentry.Flush(2 * time.Second)
		}
	}

	// Open PostgreSQL database
	db, err := sql.Open("pgx", cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("Database error: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	// Wrap with PGDB for legacy-dialect→Postgres SQL conversion
	pgdb := WrapPG(db)

	if err := initDB(pgdb.DB); err != nil {
		log.Fatalf("Schema initialization error: %v", err)
	}
	pgdb.loadSerialTables()

	server := &Server{
		config:   cfg,
		db:       pgdb,
		sessions: NewSessionStore(pgdb),
		// AI parse functions use multi-provider fallback (ai_providers.go).
		// Primary: Anthropic, fallback: Gemini, then OpenAI.
		// Complexity tiers: text→Simple, commands→Medium, images/receipts→Hard.
		parseItems:   parseItemsWithClaude,   // Simple/Hard (auto-detected by image presence)
		parseCommand: parseCommandWithClaude,  // Medium (natural language understanding)
		parseReceipt: parseReceiptWithClaude,  // Hard (image parsing + fraud detection)
	}

	// Clean expired sessions every hour
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		tickLoop("cleanExpiredSessions", ticker.C, func() {
			server.sessions.CleanExpired()
			cleanExpiredBrandSessions(pgdb)
			pruneListItemOps(pgdb)
		})
	}()

	// Money moves only while its storage-level guards exist (fail closed).
	server.moneyIndexesMissing = missingMoneyIndexes(pgdb)
	if len(server.moneyIndexesMissing) > 0 {
		log.Printf("[ledger] CRITICAL money-critical unique indexes missing %v: swap accepts, settlements and deposits are refused until they exist", server.moneyIndexesMissing)
	}

	// Release fully_free budget reservations older than 24 hours (REB-10).
	server.startFullyFreeReservationSweep()
	server.startLedgerHoldSweep()
	// Build "Download my data" files; purge deleted accounts after 30 days.
	server.startAccountDataJobs()

	// Household nudges: "added N items" once a member's burst of adds settles.
	// Off (no goroutine) unless the VAPID settings are set and valid.
	if server.config.pushOn() {
		go tickLoop("householdNudges", time.Tick(time.Minute), func() { server.sendAddedNudges(server.dbNow()) })
	}

	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// Check DB connectivity
		dbOK := true
		if err := server.db.Ping(); err != nil {
			dbOK = false
		}

		// Verify frontend assets exist (prevents deploying broken frontend)
		frontendOK := true
		if data, err := os.ReadFile("static/index.html"); err == nil {
			re := regexp.MustCompile(`(?:src|href)="(/assets/[^"]+)"`)
			for _, m := range re.FindAllStringSubmatch(string(data), -1) {
				if _, err := os.Stat("static" + m[1]); os.IsNotExist(err) {
					frontendOK = false
					break
				}
			}
		} else {
			frontendOK = false
		}

		if !frontendOK || !dbOK {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, `{"status":"degraded","frontend_ok":%v,"db_ok":%v}`, frontendOK, dbOK)
			return
		}
		w.Write([]byte(`{"status":"ok","frontend_ok":true,"db_ok":true,"version":"2026-03-15a"}`))
	})
	registerAuthRoutes(http.DefaultServeMux, server)
	http.HandleFunc("/api/list/stream", server.handleListStream)
	http.HandleFunc("/api/list", server.handleList)
	http.HandleFunc("/api/list/", server.handleList)
	http.HandleFunc("/api/list/department-order", server.handleDepartmentOrder)
	http.HandleFunc("/api/list/clear", server.handleListClear)
	http.HandleFunc("/api/list/restore", server.handleListRestore)
	http.HandleFunc("/api/list/share", server.handleShareList)
	http.HandleFunc("/api/list/swaps", server.handleListSwaps)
	http.HandleFunc("/api/shared/", server.handleSharedView)
	http.HandleFunc("/api/list/brand-resolve", server.handleBrandResolve)
	http.HandleFunc("/api/saved-lists", server.handleSavedLists)
	http.HandleFunc("/api/saved-lists/", server.handleSavedLists)
	http.HandleFunc("/api/places/autocomplete", server.handlePlacesAutocomplete)
	http.HandleFunc("/api/places/detail", server.handlePlacesDetail)
	http.HandleFunc("/api/settings", server.handleSettings)
	http.HandleFunc("/api/settings/invite", server.handleInvite)
	http.HandleFunc("/api/settings/leave-household", server.handleLeaveHousehold)
	http.HandleFunc("/api/account/export", server.handleAccountExport)
	http.HandleFunc("/api/account/export/download", server.handleAccountExportDownload)
	http.HandleFunc("/api/account/delete", server.handleAccountDelete)
	http.HandleFunc("/api/join", server.handleJoin)
	http.HandleFunc("/api/household/nudges", server.handleHouseholdNudges)
	http.HandleFunc("/api/household/at-store", server.handleAtStore)
	http.HandleFunc("/api/email", server.handleEmailWebhook)
	http.HandleFunc("/api/referral", server.handleReferral)
	http.HandleFunc("/api/referral/redeem", server.handleReferralRedeem)
	http.HandleFunc("/api/referral/claim", server.handleReferralClaim)
	http.HandleFunc("/api/rebates", server.handleRebates)
	http.HandleFunc("/api/earnings", server.handleEarnings)
	http.HandleFunc("/api/earnings/", server.handleEarnings)
	http.HandleFunc("/api/nps/dismiss", server.handleNPSDismiss)
	http.HandleFunc("/api/nps/check", server.handleNPSCheck)
	http.HandleFunc("/api/nps", server.handleNPS)
	http.HandleFunc("/api/penny/quote", server.handlePennyQuote)
	http.HandleFunc("/api/penny/nudges", server.handleRepurchaseNudges)
	http.HandleFunc("/api/admin/dashboard", server.handleAdminDashboard)
	http.HandleFunc("/api/admin/analytics", server.handleAdminAnalytics)
	http.HandleFunc("/api/admin/deals", server.handleAdminDeals)
	http.HandleFunc("/api/admin/deals/", func(w http.ResponseWriter, r *http.Request) {
		// Route /api/admin/deals/{id}/review to the review handler
		if strings.HasSuffix(r.URL.Path, "/review") {
			server.handleAdminDealReview(w, r)
			return
		}
		server.handleAdminDeals(w, r)
	})
	http.HandleFunc("/api/admin/payouts", server.handleAdminPayouts)
	http.HandleFunc("/api/admin/payouts/", server.handleAdminPayoutAction)
	http.HandleFunc("/api/admin/business-metrics", server.handleBusinessMetrics)
	http.HandleFunc("/api/admin/churn-risk", server.handleChurnRisk)
	http.HandleFunc("/api/admin/cohort-analysis", server.handleCohortAnalysis)
	http.HandleFunc("/api/admin/marketplace-health", server.handleMarketplaceHealth)
	http.HandleFunc("/api/admin/segment-analysis", server.handleSegmentAnalysis)
	http.HandleFunc("/api/admin/category-insights", server.handleCategoryInsights)
	http.HandleFunc("/api/admin/swap-predictions", server.handleSwapPredictions)
	http.HandleFunc("/api/admin/swap-propagations", server.handleSwapPropagations)
	http.HandleFunc("/api/admin/store-stats", server.handleAdminStoreStats)
	http.HandleFunc("/api/admin/category-alerts", server.handleCategoryAlerts)
	http.HandleFunc("/api/admin/backup", server.handleAdminBackup)
	http.HandleFunc("/api/wrapped", server.handleWrapped)
	http.HandleFunc("/api/milestones/check", server.handleMilestoneCheck)
	http.HandleFunc("/api/milestones/ack", server.handleMilestoneAck)
	http.HandleFunc("/api/penny/insights", server.handlePennyInsights)
	http.HandleFunc("/api/penny/forget", server.handleForgetFact)
	http.HandleFunc("/api/preferences", server.handleDietaryPreferences)
	http.HandleFunc("/api/preferences/reset", server.handlePreferenceReset)
	http.HandleFunc("/api/household/dietary", server.handleHouseholdDietary)
	http.HandleFunc("/api/household/store", server.handleHouseholdStore)
	http.HandleFunc("/api/stores", server.handleStores)
	http.HandleFunc("/api/stores/", server.handleStoreSubroute)
	http.HandleFunc("/api/price-compare", server.handlePriceComparison)
	http.HandleFunc("/api/admin/regional-swaps", server.handleRegionalSwapPerformance)
	http.HandleFunc("/api/feedback", server.handleFeedbackRoutes)
	http.HandleFunc("/api/admin/feedback", server.handleAdminFeedback)
	http.HandleFunc("/api/admin/feedback/", server.handleAdminFeedbackByID)

	// --- Watt Data (CPG brand manager outreach) ---
	http.HandleFunc("/api/admin/watt/trait-search", server.handleWattTraitSearch)
	http.HandleFunc("/api/admin/watt/brand-search", server.handleWattBrandSearch)
	http.HandleFunc("/api/admin/watt/resolve", server.handleWattEntityResolve)

	// --- A/B Testing ---
	http.HandleFunc("GET /api/ab/variant", handleGetVariant(server))
	http.HandleFunc("POST /api/ab/event", handleTrackABEvent(server))
	http.HandleFunc("GET /api/admin/ab-tests", handleListABTests(server))
	http.HandleFunc("POST /api/admin/ab-tests", handleCreateABTest(server))
	http.HandleFunc("GET /api/admin/ab-tests/{name}/results", handleABTestResults(server))
	http.HandleFunc("POST /api/admin/ab-tests/{name}/resolve", handleResolveABTest(server))

	// --- Brand Portal (M4) ---
	http.HandleFunc("/brand/register", server.handleBrandRegister)
	http.HandleFunc("/brand/login", server.handleBrandLogin)
	http.HandleFunc("/brand/me", server.handleBrandMe)
	http.HandleFunc("/brand/logout", server.handleBrandLogout)
	http.HandleFunc("/brand/dashboard", server.handleBrandDashboard)
	http.HandleFunc("/brand/deals", server.handleBrandDeals)
	http.HandleFunc("/brand/deals/", server.handleBrandDeals)
	http.HandleFunc("/brand/category-intel/", server.handleCategoryIntel)
	http.HandleFunc("/brand/deal-performance/", server.handleBrandDealPerformance)
	http.HandleFunc("/brand/optimize/", server.handleOptimizeDeal)
	http.HandleFunc("/brand/pricing-tiers", server.handlePricingTiers)
	http.HandleFunc("/brand/transactions", server.handleBrandTransactions)
	http.HandleFunc("/brand/funding", server.handleBrandFunding)
	http.HandleFunc("/brand/statement", server.handleBrandStatement)
	http.HandleFunc("/brand/deposit", server.handleBrandDeposit)
	http.HandleFunc("/brand/deposit-status", server.handleBrandDepositStatus)
	http.HandleFunc("/brand/export", server.handleBrandExport)
	http.HandleFunc("/brand/stripe-webhook", server.handleStripeWebhook)
	http.HandleFunc("/brand/unsubscribe", server.handleBrandUnsubscribe)
	http.HandleFunc("/brand/verify", server.handleBrandVerify)
	http.HandleFunc("/brand/verify/resend", server.handleBrandVerifyResend)
	http.HandleFunc("/brand/competitive-intel", server.handleCompetitiveIntel)
	http.HandleFunc("/brand/category-alerts", server.handleCategoryAlerts)
	http.HandleFunc("/brand/category-report/", server.handleCategoryReport)
	http.HandleFunc("/brand/subscription", server.handleBrandSubscription)
	http.HandleFunc("/brand/feedback", server.handleBrandFeedback)
	http.HandleFunc("/brand/logo", server.handleBrandLogoUpload)
	http.HandleFunc("/brand/logo/", server.handleBrandLogoServe)

	http.HandleFunc("/api/avatar", server.handleAvatar)
	http.HandleFunc("/api/avatar/", server.handleAvatar)
	http.HandleFunc("/api/categories", server.handleCategories)
	http.HandleFunc("/api/brands", server.handleBrands)
	http.HandleFunc("/api/logo", server.handleLogoProxy)
	http.HandleFunc("/api/trips", server.handleTrips)
	http.HandleFunc("/api/bug-report", server.handleBugReport)

	// --- Fully Free Trial Campaigns ---
	http.HandleFunc("/api/receipt/verify", server.handleFullyFreeReceiptVerify)
	http.HandleFunc("/api/rebates/pending", server.handleFullyFreeRebates)

	// --- Receipt Reading (M7) ---
	http.HandleFunc("/api/receipts", server.handleReceipts)
	http.HandleFunc("/api/receipts/", server.handleReceiptRouting)
	http.HandleFunc("/api/receipts/claims", server.handleSwapClaims)

	http.HandleFunc("/privacy", handlePrivacyPolicy)
	http.HandleFunc("/terms", handleTerms)

	// --- Embeddable View (for vibeflourishing.com pitch deck) ---
	http.HandleFunc("/embed", func(w http.ResponseWriter, r *http.Request) {
		// Serve the consumer SPA at /embed — the React app handles embed mode
		// Security headers for embed are handled in the outer middleware (conditional X-Frame-Options)
		http.ServeFile(w, r, "static/index.html")
	})
	http.HandleFunc("/embed/", func(w http.ResponseWriter, r *http.Request) {
		// Serve sub-paths under /embed (e.g., /embed/list, /embed/penny)
		http.ServeFile(w, r, "static/index.html")
	})

	// Serve the React frontends. Two separate SPAs:
	// - Consumer app (static/) at app.groflo.io
	// - Brand portal (static-brand/) at {APP_BASE_URL}/brand/ (registerBrandPortal)
	//   and, if a brand(s).* host is ever attached, at that host's root
	// Known files are served directly, probes get 404, app routes get index.html (serveSPA).
	// /r/{code} referral links and /join/:code inject dynamic OG tags for social previews.
	// The brand portal at {APP_BASE_URL}/brand/ (owner decision 2026-12-13).
	registerBrandPortal(http.DefaultServeMux, "static-brand")
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// Return 404 JSON for unknown /api/ paths (don't fall through to SPA)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeNotFound(w, "Not found")
			return
		}

		// penny.rallytasks.com serves the consumer app directly (no redirect)
		// app.groflo.io continues to work as-is

		// Brand portal: serve from static-brand/ for brand(s).* subdomain
		host := r.Host
		if strings.HasPrefix(host, "brand.") || strings.HasPrefix(host, "brands.") || strings.HasPrefix(host, "brands-") || strings.HasPrefix(host, "brand-") {
			// Skip /brand/ API routes (handled by registered handlers)
			if strings.HasPrefix(r.URL.Path, "/brand/") {
				writeNotFound(w, "Not found")
				return
			}
			serveSPA(w, r, "static-brand", func(w http.ResponseWriter, r *http.Request) {
				http.ServeFile(w, r, "static-brand/index.html")
			})
			return
		}

		// Consumer app: serve from static/ (serveSPA answers 404 to probes like /.env).
		serveSPA(w, r, "static", func(w http.ResponseWriter, r *http.Request) {
			// B2: Inject dynamic OG tags for referral and invite links
			if strings.HasPrefix(r.URL.Path, "/r/") || strings.HasPrefix(r.URL.Path, "/join/") || strings.HasPrefix(r.URL.Path, "/shared/") {
				serveWithOGTags(w, r)
				return
			}
			http.ServeFile(w, r, "static/index.html")
		})
	})

	// Panic recovery, legacy-host redirects, security headers and request
	// logging around every route (appHandler).
	handler := server.appHandler(http.DefaultServeMux)

	safeGo("warmLogoCache", server.warmLogoCache)

	// Prune stale rate-limiter entries every 5 minutes
	go tickLoop("pruneLimiters", time.Tick(5*time.Minute), func() { pruneLimiters(server) })

	// Weekly brand email digest (checks hourly, sends every 7 days per brand)
	safeGo("brandDigestLoop", server.runBrandDigestLoop)

	// Learning loop: derives insights from raw signals every 6 hours
	safeGo("learningLoop", server.runLearningLoop)

	// Daily metrics aggregation: deal performance, category insights, business metrics
	safeGo("dailyMetricsLoop", server.runDailyMetricsLoop)

	// Keep-alive: self-ping every 4 minutes to prevent Railway from sleeping the container
	go func() {
		time.Sleep(30 * time.Second) // Wait for server to be ready
		for {
			time.Sleep(4 * time.Minute)
			safely("keepalive", func() {
				resp, err := http.Get("http://localhost:" + cfg.Port + "/health")
				if err != nil {
					log.Printf("[keepalive] self-ping failed: %v", err)
				} else {
					resp.Body.Close()
					if resp.StatusCode != 200 {
						log.Printf("[keepalive] self-ping returned %d", resp.StatusCode)
					}
				}
			})
		}
	}()

	log.Printf("Groflo is running on http://localhost:%s", cfg.Port)
	log.Fatal(newHTTPServer(":"+cfg.Port, handler).ListenAndServe())
}

// newCrossSiteGuard refuses a browser's unsafe request (POST, PUT, PATCH,
// DELETE) from another origin: a Sec-Fetch-Site other than same-origin or
// none, or, without that header, an Origin whose host is not the request's
// (net/http's CrossOriginProtection). The session cookie is SameSite=Lax and
// every *.rallytasks.com app is the same site, so the cookie alone would let
// a page on another Rally app act for the shopper. A request with neither
// header is not a browser's and passes. The paths below are exempt: no
// shopper's cookie authorises them (Stripe signs its webhook, SendGrid's
// carries the secret, the unsubscribe link is signed, and the Clerk exchange
// reads only a Bearer token).
func newCrossSiteGuard() *http.CrossOriginProtection {
	g := http.NewCrossOriginProtection()
	for _, pattern := range []string{
		"POST /brand/stripe-webhook",
		"POST /api/email",
		"/brand/unsubscribe",
		"POST /auth/clerk/exchange",
	} {
		g.AddInsecureBypassPattern(pattern)
	}
	g.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Printf("[csrf] refused %s %s (Sec-Fetch-Site %q, Origin %q)", r.Method, r.URL.Path, r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin"))
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Request refused."})
	}))
	return g
}

// appHandler wraps mux with what every request gets: panic recovery, the
// legacy thrift.ly redirects, the security headers (CSP, framing, HSTS, the
// /embed CORS answer), the cross-site guard and request logging. main serves
// it; tests drive it.
func (s *Server) appHandler(mux http.Handler) http.Handler {
	mux = newCrossSiteGuard().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rv := recover(); rv != nil {
				log.Printf("[panic] %s %s: %v", r.Method, r.URL.Path, rv)
				sentry.CurrentHub().Recover(rv)
				sentry.Flush(2 * time.Second)
				http.Error(w, "Internal server error", http.StatusInternalServerError)
			}
		}()

		// 301 redirect: legacy thrift.ly hosts → groflo.io. Catches existing
		// SMS share links, email signatures, bookmarks, and search results
		// that point at the old domain. Required for ≥12 months per panel R5
		// (household continuity). Strip the port if present (Railway adds one).
		host := r.Host
		if i := strings.Index(host, ":"); i >= 0 {
			host = host[:i]
		}
		var redirectHost string
		switch host {
		case "thrift.ly", "www.thrift.ly":
			redirectHost = "groflo.io"
		case "app.thrift.ly":
			redirectHost = "app.groflo.io"
		case "brand.thrift.ly", "brands.thrift.ly":
			redirectHost = "brands.groflo.io"
		case "deck.thrift.ly":
			redirectHost = "deck.groflo.io"
		}
		if redirectHost != "" {
			target := "https://" + redirectHost + r.URL.RequestURI()
			log.Printf("[redirect] %s%s → %s", r.Host, r.URL.RequestURI(), target)
			http.Redirect(w, r, target, http.StatusMovedPermanently)
			return
		}

		// Security headers
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		// Embed routes: allow framing by approved origins; all other routes: DENY
		if strings.HasPrefix(r.URL.Path, "/embed") {
			w.Header().Set("Content-Security-Policy", cspHeader(r.URL.Path))
			// Dynamic CORS origin for approved embed hosts
			origin := r.Header.Get("Origin")
			allowedOrigins := map[string]bool{"https://vibeflourishing.com": true, "https://deck.groflo.io": true, "https://deck.thrift.ly": true}
			if allowedOrigins[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
			} else {
				w.Header().Set("Access-Control-Allow-Origin", "https://vibeflourishing.com")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			// Handle CORS preflight
			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}
		} else {
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Security-Policy", cspHeader(r.URL.Path))
		}
		if s.config.SecureCookies {
			w.Header().Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains")
		}
		log.Printf("[req] %s %s (Content-Length: %d)", r.Method, r.URL.Path, r.ContentLength)
		rec := &statusRecorder{ResponseWriter: w, statusCode: 200}
		mux.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("[res] %s %s → %d", r.Method, r.URL.Path, rec.statusCode)
		}
	})
}

// pruneLimiters drops stale entries from every rate-limiter map and from the
// logo miss cache. main runs it every five minutes.
func pruneLimiters(server *Server) {
	pruneBucketLimiter(&server.clerkExchangeIPLimiter, clerkExchangeWindow)
	pruneBucketLimiter(&server.parseLimiter, time.Hour)
	// Holds the 24-hour fully free verification limit ("ff_" keys) too.
	pruneBucketLimiter(&server.earningsUploadLimiter, 24*time.Hour)
	pruneBucketLimiter(&server.npsSubmitLimiter, time.Hour)
	pruneBucketLimiter(&server.placesLimiter, 24*time.Hour)
	pruneBucketLimiter(&server.inviteLimiter, inviteLinkWindow)
	pruneBucketLimiter(&brandLoginIPLimiter, 10*time.Minute)
	pruneBucketLimiter(&receiptSlotLimiter, 7*24*time.Hour)
	pruneBucketLimiter(&receiptAttemptLimiter, 7*24*time.Hour)
	pruneBucketLimiter(&server.logoFetchLimiter, time.Minute)
	pruneBucketLimiter(&brandDealWriteLimiter, brandDealWriteWindow)
	pruneBucketLimiter(&bugReportLimiter, time.Hour)
	pruneBucketLimiter(&abResolveLimiter, abResolveWindow)
	pruneBucketLimiter(&abEventLimiter, abEventWindow)
	pruneBucketLimiter(&brandDepositLimiter, brandDepositWindow)
	pruneBucketLimiter(&adminPayoutLimiter, adminPayoutWindow)
	pruneBucketLimiter(&accountActionLimiter, time.Hour)
	pruneBucketLimiter(&cashOutLimiter, cashOutWindow)
	pruneBucketLimiter(&venmoSaveLimiter, cashOutWindow)
	server.pruneLogoMisses()
}

// newHTTPServer bounds how long a client may take to send its headers and how
// long an idle keep-alive connection is held. It sets no ReadTimeout or
// WriteTimeout: /api/list/stream is server-sent events and receipt and email
// uploads can be slow on mobile.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
