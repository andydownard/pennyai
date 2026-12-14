package main

import (
	"sync"
	"sync/atomic"
	"time"
)

// =============================================================================
// CONFIGURATION
// =============================================================================

type Config struct {
	AnthropicAPIKey     string
	LogoDevToken        string
	LogoDevSecret       string
	GooglePlacesAPIKey  string
	NPSIntervalDays     int
	Port                string
	DatabaseURL         string
	WebhookBaseURL      string
	EmailWebhookSecret  string // EMAIL_WEBHOOK_SECRET: must match ?secret= on the SendGrid Inbound Parse URL
	VAPID               vapidConfig // VAPID_*: household nudges (web push); the zero value means off
	AppBaseURL          string // public app address (APP_BASE_URL, else WEBHOOK_BASE_URL, else default), no trailing slash
	SecureCookies       bool
	TestMode            bool
	BrandFundsRequired  bool // BRAND_FUNDS_REQUIRED=1: refuse accepts and hide deals the brand's funds cannot cover
	SendGridAPIKey      string
	BlueCartAPIKey      string
	GitHubPAT           string   // personal access token for creating issues
	GitHubRepo          string   // "owner/repo" format
	StripeSecretKey     string   // Stripe secret key (sk_live_... or sk_test_...)
	StripeWebhookSecret string   // Stripe webhook signing secret (whsec_...)
	WattAPIKey          string   // Watt Data API key (watt_...) for CPG brand manager lookup
	BcryptCost          int      // bcrypt cost factor (0 = DefaultCost, set to 4 in tests for speed)
	AdminClerkUserIDs   []string // ADMIN_CLERK_USER_IDS: Clerk user ids that are admins
	GeminiAPIKey        string   // Google Gemini API key
	OpenAIAPIKey        string   // OpenAI API key
	// ShopperCashoutEnabled (SHOPPER_CASHOUT_ENABLED=1) opens the shopper's
	// Cash out. Off by default until the legacy rows are reconciled
	// (DEPLOYMENT.md); admin Start payout works either way.
	ShopperCashoutEnabled bool
}

// FeedbackRequest represents a founder feedback item destined for the roadmap.
type FeedbackRequest struct {
	ID             int    `json:"id"`
	UserID         string `json:"user_id"`
	Body           string `json:"body"`
	Type           string `json:"type"`
	Urgency        string `json:"urgency"`
	Status         string `json:"status"`
	AdminNotes     string `json:"admin_notes,omitempty"`
	GitHubIssueURL string `json:"github_issue_url,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	UserName       string `json:"user_name,omitempty"`
}

// =============================================================================
// DOMAIN TYPES
// =============================================================================

// User represents a row in the users table.
type User struct {
	ID          string
	Name        string
	Email       string
	HouseholdID int
	CreatedAt   string
}

// Session represents an authenticated user session.
type Session struct {
	UserID      string
	PhoneNumber string // legacy: sessions minted before phones were removed may carry one; never used
	AuthMethod  string // "clerk" (Rally sign-in) or "test"
	CreatedAt   time.Time
}

// ListItem is the full representation of a grocery list item.
type ListItem struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	Brand         string `json:"brand"`
	Department    string `json:"department"`
	Quantity      int    `json:"quantity"`
	Size          string `json:"size"`
	Notes         string `json:"notes"`
	Source        string `json:"source"`
	Checked       bool   `json:"checked"`
	Urgent        bool   `json:"urgent"`
	CreatedAt     string `json:"created_at"`
	AddedByName   string `json:"added_by_name"`
	ClaimedByID      *string `json:"claimed_by_id"`
	ClaimedByName    string `json:"claimed_by_name"`
	SwapSavingsCents int    `json:"swap_savings_cents"`
	Emoji            string `json:"emoji"`
	// CheckedByID/CheckedByName name the household member who checked the
	// item off; null when unchecked, checked before the column existed, or
	// when the checker is no longer in the owner's household.
	CheckedByID   *string `json:"checked_by_id"`
	CheckedByName *string `json:"checked_by_name"`
	// Version changes whenever the row changes. DELETE /api/list/{id}?version=
	// deletes the item only while it is unchanged.
	Version string `json:"version"`
	// CheckVersion (list_items.version) counts changes to Checked. The
	// offline queue sends it back as "version" on a check-off so the server
	// can refuse a replay made against an older state (Build req 7).
	CheckVersion int `json:"check_version"`
	// OpVersion is set only on a check-off answer that carried op_id or
	// version: the check version that op committed at (for a replay, the one
	// it committed then, not a newer one). The queue bases the next op for
	// this item on it.
	OpVersion *int `json:"op_version,omitempty"`
	// SponsoredBrand names the brand of the paid swap accepted for this item
	// ("" when none), so every surface can show "Sponsored · Brand".
	SponsoredBrand string `json:"sponsored_brand"`
}

// SkippedItem represents a parsed item that was not added. Reason indicates why:
// - "duplicate": already exists on the user's list (ExistingID set)
// - "ambiguous": input was too vague for Penny to parse into a specific item
type SkippedItem struct {
	Parsed     ParsedItem `json:"parsed"`
	ExistingID int        `json:"existing_id"`
	Reason     string     `json:"reason,omitempty"`
	RawInput   string     `json:"raw_input,omitempty"`
}

// SavedListSummary is a lightweight saved list for display in chat.
type SavedListSummary struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	ItemCount int    `json:"item_count"`
	StoreName string `json:"store_name,omitempty"`
	IsMaster  bool   `json:"is_master,omitempty"`
}

// ParseResponse is the response format for the parse-and-add endpoint.
type ParseResponse struct {
	Items                []ListItem            `json:"items"`
	Skipped              []SkippedItem         `json:"skipped"`
	Added                int                   `json:"added"`
	Removed              []ListItem            `json:"removed,omitempty"`
	Updated              []ListItem            `json:"updated,omitempty"`
	Checked              []ListItem            `json:"checked,omitempty"`
	Action               string                `json:"action,omitempty"`
	Message              string                `json:"message,omitempty"`
	PennyLine            string                `json:"penny_line,omitempty"` // a line Penny types instead of her default (fully_free accept)
	BrandDisambiguations []BrandDisambiguation `json:"brand_disambiguations,omitempty"`
	SavedLists           []SavedListSummary    `json:"saved_lists,omitempty"`
	PendingSwap          *PendingSwap          `json:"pending_swap,omitempty"`
	SwapCreditsCents     int                   `json:"swap_credits_cents,omitempty"`
	ReceiptBy            string                `json:"receipt_by,omitempty"` // swap accept: when the receipt must be in (RFC 3339)
	DuplicateWarnings    []DuplicateWarning    `json:"duplicate_warnings,omitempty"`
	// Receipt and trip results (build requirement 5). A replayed receipt
	// carries the stored receipt's id, trip and verified swap count.
	ReceiptID     int `json:"receipt_id,omitempty"`
	TripID        int `json:"trip_id,omitempty"`
	SwapsVerified int `json:"swaps_verified,omitempty"`
}

// DuplicateWarning indicates another household member recently added the same item.
type DuplicateWarning struct {
	ItemName  string `json:"item_name"`
	AddedBy   string `json:"added_by"`   // first name of the other member
	HoursAgo int    `json:"hours_ago"`   // how many hours ago they added it
}

// BrandDisambiguation represents a brand choice the user needs to make.
type BrandDisambiguation struct {
	ItemID          int      `json:"item_id"`
	ProductCategory string   `json:"product_category"`
	CurrentBrand    string   `json:"current_brand"`
	Alternatives    []string `json:"alternatives"`
	AutoAssigned    bool     `json:"auto_assigned,omitempty"`
}

// cachedLogo is a brand logo held in the in-memory logo cache.
type cachedLogo struct {
	data        []byte
	contentType string
}

// sseClient represents a connected SSE client listening for list updates.
type sseClient struct {
	householdID int64
	userID      string
	ch          chan []byte
}

// Server holds all runtime state for the HTTP server.
type Server struct {
	config       Config
	db           *PGDB // PostgreSQL-compatible wrapper (see pgcompat.go)
	// NOTE: reportDB removed — reporting queries now use the same Postgres db.
	sessions     *SessionStore
	parseItems   func(apiKey, text string, images []string) ([]ParsedItem, error)
	parseCommand func(apiKey, text string, items []ListItem, name, learningContext string) (*ParsedCommand, error)
	parseReceipt func(apiKey string, images []string, currentItems []ListItem) ([]string, error)
	// receiptEnhancer runs a stored receipt's structured extraction and swap
	// verification; nil means processReceiptEnhanced. Tests stub it.
	receiptEnhancer func(userID string, receiptID int, matchedNames []string, images []string)
	// pushSend sends one household nudge of a kind to one device and returns
	// the push service's status; nil means sendWebPush. Tests stub it.
	pushSend func(dev pushDevice, kind string, payload []byte) (int, error)
	// moneyIndexesMissing lists money-critical unique indexes absent at boot.
	// While non-empty, accepts, settlements and deposits answer 503.
	moneyIndexesMissing []string
	logoCache    sync.Map // domain -> *cachedLogo
	parseCache   sync.Map // normalized text -> *parseCacheEntry, at most parseCacheMaxEntries

	// parseCacheMu serializes parse cache inserts (storeParsed).
	parseCacheMu sync.Mutex

	// SSE clients for real-time list updates: key = *sseClient, value = struct{}
	sseClients sync.Map

	// Cached LLM-generated Penny quotes, keyed by context (login, chime, done)
	pennyQuoteMu   sync.Mutex
	pennyQuotes    map[string][]string
	pennyQuoteLast time.Time // rate limit: one LLM call per 10s max

	// Per-user parse rate limiter: userID -> *rateBucket (sliding window, 30 req/hour)
	parseLimiter sync.Map
	// Per-user earnings upload rate limiter: userID -> *rateBucket (5 uploads/hour)
	earningsUploadLimiter sync.Map
	// Per-user NPS submit rate limiter: userID -> *rateBucket (3 submissions/hour)
	npsSubmitLimiter sync.Map
	// Household invite limiter: "inviter:<userID>" -> *rateBucket. Caps how many
	// invite links one user can mint per day.
	inviteLimiter sync.Map
	// Per-IP Rally sign-in exchange limiter: IP -> *rateBucket (20 req/10min)
	clerkExchangeIPLimiter sync.Map
	// Per-user Google Places limiter: userID -> *rateBucket (60/min) and
	// "day:"+userID -> *rateBucket (500/day), shared by autocomplete and detail.
	placesLimiter sync.Map
	// Per-IP limiter on Logo.dev fetches made by the public /api/logo proxy:
	// IP -> *rateBucket (60/min). Cached and stored logos are never limited.
	logoFetchLimiter sync.Map
	// Logo.dev misses: lower-cased domain -> time.Time of the miss. A miss
	// younger than logoMissTTL answers 404 without another fetch.
	logoMiss sync.Map
	// Number of keys in logoCache; storeLogo stops adding at logoCacheMaxEntries.
	logoCacheCount atomic.Int64
	// Number of keys in logoMiss; recordLogoMiss stops adding at logoMissMaxEntries.
	logoMissCount atomic.Int64
}

// BrandDeal represents an active swap deal from the brand_deals table.
type BrandDeal struct {
	ID                  int    `json:"id"`
	CompetitorProduct   string `json:"competitor_product"`
	OfferBrand          string `json:"offer_brand"`
	OfferProduct        string `json:"offer_product"`
	DiscountCents       int    `json:"discount_cents"`
	TotalBudgetCents    int    `json:"daily_budget_cents"` // JSON tag kept for backward compat (was daily_budget_cents, renamed B15)
	BudgetSpentCents    int    `json:"budget_spent_cents"`
	// Held by fully_free accepts awaiting a receipt (REB-10): unavailable, not spent.
	BudgetReservedCents int    `json:"budget_reserved_cents"`
	Status              string `json:"status"`
	StartsAt            string `json:"starts_at"`
	EndsAt              string `json:"ends_at"`
	CreatedAt           string `json:"created_at"`
	// Price comparison & why data (M1 swap card redesign)
	OfferPriceCents     int    `json:"offer_price_cents"`
	CompetitorPriceCents int   `json:"competitor_price_cents"`
	OfferSize           string `json:"offer_size"`
	CompetitorSize      string `json:"competitor_size"`
	OfferUnitPrice      string `json:"offer_unit_price"`
	CompetitorUnitPrice string `json:"competitor_unit_price"`
	UnitLabel           string `json:"unit_label"`
	WhyBullets          string `json:"why_bullets"`
	AllergenNotes       string `json:"allergen_notes"`
	// Sprint 3: swap type expansion
	DealType         string `json:"deal_type"`
	QuantityOffered  int    `json:"quantity_offered"`
	TrialProductName string `json:"trial_product_name"`
	TrialSize        string `json:"trial_size"`
	CampaignTag      string `json:"campaign_tag"`
	// Fully Free Trial fields
	MaxRebateCents         int    `json:"max_rebate_cents"`
	PlatformFeeCents       int    `json:"platform_fee_cents"`
	RequireVerifiedIdentity int   `json:"require_verified_identity"`
	ReceiptGraceDays       int    `json:"receipt_grace_days"`
	UPC                    string `json:"upc"`
	// Campaign review (compliance)
	ReviewStatus string `json:"review_status,omitempty"`
	ReviewNote   string `json:"review_note,omitempty"`
	ReviewedBy   string `json:"reviewed_by,omitempty"`
	ReviewedAt   string `json:"reviewed_at,omitempty"`
	SubmittedAt  string `json:"submitted_at,omitempty"`
}

// PendingSwap represents a swap offer matched to a list item.
type PendingSwap struct {
	DealID             int    `json:"deal_id"`
	ItemID             int    `json:"item_id"`
	OfferBrand         string `json:"offer_brand"`
	OfferProduct       string `json:"offer_product"`
	CompetitorProduct  string `json:"competitor_product"`
	DiscountCents      int    `json:"discount_cents"`
	// Price comparison fields (zero values = graceful degradation)
	OfferPriceCents    int    `json:"offer_price_cents"`
	OriginalPriceCents int    `json:"original_price_cents"`
	OfferSize          string `json:"offer_size"`
	OriginalSize       string `json:"original_size"`
	OfferUnitPrice     string `json:"offer_unit_price"`
	OriginalUnitPrice  string `json:"original_unit_price"`
	SavingsPercent     int    `json:"savings_percent"`
	// ReceiptBy is when the receipt must be in (RFC 3339), for "Add it by ...".
	ReceiptBy          string `json:"receipt_by,omitempty"`
	// Why panel
	WhyBullets      []string `json:"why_bullets"`
	AllergenWarning string   `json:"allergen_warning,omitempty"`
	// Sprint 3: swap type expansion
	DealType         string `json:"deal_type"`
	QuantityOffered  int    `json:"quantity_offered,omitempty"`
	TrialProductName string `json:"trial_product_name,omitempty"`
	TrialSize        string `json:"trial_size,omitempty"`
	CampaignTag      string `json:"campaign_tag,omitempty"`
	EndsAt           string `json:"ends_at,omitempty"`
	// Store-aware pricing
	StoreName string `json:"store_name,omitempty"`
	// v1 Stretch: rich product descriptions
	ProductDescription string   `json:"product_description,omitempty"`
	KeyBenefits        []string `json:"key_benefits,omitempty"`
	BrandStory         string   `json:"brand_story,omitempty"`
	// Fully Free Trial fields
	MaxRebateCents int    `json:"max_rebate_cents,omitempty"`
	UPC            string `json:"upc,omitempty"`
}

// EarningTransaction represents a single swap rebate for the earnings screen.
type EarningTransaction struct {
	ID                  int    `json:"id"`
	OfferBrand          string `json:"offer_brand"`
	OfferProduct        string `json:"offer_product"`
	CompetitorProduct   string `json:"competitor_product"`
	OriginalItemName    string `json:"original_item_name"`
	AmountCents         int    `json:"amount_cents"`
	Status              string `json:"status"`
	CreatedAt           string `json:"created_at"`
	AttachmentPath      string `json:"attachment_path"`
	VerifiedAmountCents int    `json:"verified_amount_cents,omitempty"`
	VerifiedAt          string `json:"verified_at,omitempty"`
	DealType            string `json:"deal_type,omitempty"`
	// State is rebateState's word: needs_receipt, checked, available,
	// sending, paid or ended.
	State       string `json:"state"`
	AvailableOn string `json:"available_on"` // checked: when it becomes available
	ReceiptDue  string `json:"receipt_due"`  // needs_receipt: the receipt deadline, when one is enforced
	ReviewReceiptID int `json:"review_receipt_id,omitempty"` // needs_ok: the receipt whose line waits for the shopper's OK
	PaidAt      string `json:"paid_at"`      // paid: when the transfer was confirmed
	SentTo      string `json:"sent_to"`      // sending/paid: the Venmo username
	PayoutID    int64  `json:"payout_id"`
}

// EarningsResponse is the JSON response for GET /api/earnings. Coming
// (needs a receipt, or checked and waiting for its date), Available, Sending
// and Paid never overlap; Paid counts only confirmed transfers. The
// Available, Coming, NeedsReceipt and Sending figures cover every rebate,
// whatever ?days= says and however many rows are listed. The older Total,
// Pending (Coming) and Paid figures cover the listed rows, as before.
type EarningsResponse struct {
	Transactions      []EarningTransaction `json:"transactions"`
	TotalCents        int                  `json:"total_cents"`
	PendingCents      int                  `json:"pending_cents"`
	PaidCents         int                  `json:"paid_cents"`
	DisplayAmount     string               `json:"display_amount"`
	// AvailableCents is proven money past its hold, in no payout and not yet
	// paid (payableRebateSQL). The Home header shows only this number.
	AvailableCents int `json:"available_cents"`
	ComingCents    int `json:"coming_cents"`
	// NeedsReceiptCents is accepted swaps still waiting for a receipt (no
	// receipt claim in yet). The receipt reminder uses only this.
	NeedsReceiptCents int `json:"needs_receipt_cents"`
	// NeedsOKCount is the lines on receipts the shopper sent that wait for
	// their OK in the check-item review, for any open swap of theirs or a
	// housemate's: the sender is the one who answers (PR 160 re-check item
	// 8). NeedsOKReceiptID is the oldest such receipt, the one Home opens.
	NeedsOKCount     int `json:"needs_ok_count"`
	NeedsOKReceiptID int `json:"needs_ok_receipt_id,omitempty"`
	// ReceiptsReading is true while a receipt the shopper sent is still
	// being read; the app checks again until it is false.
	ReceiptsReading bool `json:"receipts_reading"`
	SendingCents      int                  `json:"sending_cents"`
	VenmoUsername     string               `json:"venmo_username"`
	CashoutEnabled    bool                 `json:"cashout_enabled"` // SHOPPER_CASHOUT_ENABLED=1
	LastPayout        *payoutSummary       `json:"last_payout"`
	FailedPayouts     []payoutSummary      `json:"failed_payouts"` // failed, to the username still saved
	Celebrate         *payoutSummary       `json:"celebrate"`
}

// itemData is an internal helper for collecting items to save to a saved list.
type itemData struct {
	Name       string
	Brand      string
	Department string
	Quantity   int
	Size       string
	Notes      string
}

// =============================================================================
// REQUEST TYPES — named structs for JSON request decoding
// =============================================================================

// --- List requests ---

type ParseAndAddRequest struct {
	Text           string   `json:"text"`
	Image          string   `json:"image"`
	Images         []string `json:"images"`
	SwapDealID     int      `json:"swap_deal_id"`
	SwapItemID     int      `json:"swap_item_id"`
	IsReceipt      bool     `json:"is_receipt"`
	TripID         int      `json:"trip_id"` // the trip a receipt proves; 0 = the current one
	DeclineReason  string   `json:"decline_reason"`
	TimeToActionMs int      `json:"time_to_action_ms"`
	WhyTapped      bool     `json:"why_tapped"`
	// The shopper's UTC offset at accept, minutes east of UTC; nil when not
	// sent (acceptOffsetMinutes).
	TzOffsetMinutes *int `json:"tz_offset_minutes"`
}

type ListAddRequest struct {
	Name       string `json:"name"`
	Department string `json:"department"`
	Quantity   int    `json:"quantity"`
}

type ListEditRequest struct {
	Name       *string `json:"name"`
	Brand      *string `json:"brand"`
	Department *string `json:"department"`
	Quantity   *int    `json:"quantity"`
	Size       *string `json:"size"`
	Notes      *string `json:"notes"`
}

type BrandResolveRequest struct {
	ItemID          int    `json:"item_id"`
	Brand           string `json:"brand"`
	ProductCategory string `json:"product_category"`
}

// --- Feedback requests ---

type FeedbackSubmitRequest struct {
	Body    string `json:"body"`
	Type    string `json:"type"`
	Urgency string `json:"urgency"`
}

type FeedbackTriageRequest struct {
	Status     *string `json:"status"`
	AdminNotes *string `json:"admin_notes"`
}

// --- Saved list requests ---

type SavedListCreateRequest struct {
	Name      string `json:"name"`
	StoreName string `json:"store_name"`
	Items     []struct {
		Name       string `json:"name"`
		Brand      string `json:"brand"`
		Department string `json:"department"`
		Quantity   int    `json:"quantity"`
		Size       string `json:"size"`
		Notes      string `json:"notes"`
	} `json:"items"`
}

type SavedListMergeRequest struct {
	Items []struct {
		Name       string `json:"name"`
		Brand      string `json:"brand"`
		Department string `json:"department"`
		Quantity   int    `json:"quantity"`
		Size       string `json:"size"`
		Notes      string `json:"notes"`
	} `json:"items"`
}

// =============================================================================
// DATABASE INTERFACES
// =============================================================================

// dbExecer is satisfied by both *PGDB and *PGTx (defined in pgcompat.go),
// allowing helper functions in db.go to accept either a connection or an
// active transaction without changing their signatures.
