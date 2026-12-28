package certificate

// InvalidError is an ErrInvalid that says why, as the problem code the API
// answers (docs/problem-codes.md and docs/certificate-template-errors.md).
type InvalidError struct{ Code string }

func (e *InvalidError) Error() string { return "certificate: invalid: " + e.Code }

func (e *InvalidError) Is(target error) bool { return target == ErrInvalid }

func invalid(code string) error { return &InvalidError{Code: code} }

// ConflictError is an ErrConflict that says why, as the problem code the API
// answers.
type ConflictError struct{ Code string }

func (e *ConflictError) Error() string { return "certificate: conflict: " + e.Code }

func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

func conflict(code string) error { return &ConflictError{Code: code} }

// The Award certificates' refusals (docs/award-certificates.md): the version
// asked for is not the last published one, the last one does not give the
// Award to the certificate's Ticket, and the Competition is cancelled.
const (
	CodeResultOutdated    = "result_outdated"
	CodeAwardNotGranted   = "award_not_granted"
	CodeCompetitionStatus = "competition_status"
)

// CodeReplaced refuses a reissue that asked for it (ReissueInput) once a later
// certificate took the place of the one it names (409).
const CodeReplaced = "certificate_replaced"

// Issuance, mail and template selection. These codes carry no information about
// the owner or Event of a Ticket or template.
const (
	CodeTicketInvalid          = "ticket_invalid"
	CodeAttendanceRuleRequired = "attendance_rule_required"
	CodeTemplateFromInvalid    = "template_from_invalid"
	CodeTemplateIDRequired     = "template_id_required"
	CodeBindingScopeInvalid    = "binding_scope_invalid"
	CodeBindingScopeKeyInvalid = "binding_scope_key_invalid"
	CodeTemplateBindingInvalid = "template_binding_invalid"
	CodeTemplateAwardMissing   = "template_award_title_missing"
	CodeResendScopeInvalid     = "resend_scope_invalid"
)

// UnavailableError is a renderer that could not be reached, is not set up
// or failed on its side (a 5xx): a later try may pass. It is not
// ErrInvalid, so an issuance job tries it again; the API answers 503 with
// its code. Err is the cause, for the log.
type UnavailableError struct {
	Code string
	Err  error
}

func (e *UnavailableError) Error() string {
	if e.Err == nil {
		return "certificate: unavailable: " + e.Code
	}
	return "certificate: unavailable: " + e.Code + ": " + e.Err.Error()
}

func (e *UnavailableError) Unwrap() error { return e.Err }

// notSetUp is a store or queue core runs without (configuration): 503 with
// code, as a renderer not set up; never ErrInvalid, which is the caller's
// mistake (400).
func notSetUp(code string) error {
	return &UnavailableError{Code: code}
}

// rendererUnavailable is the renderer down or missing, with its cause.
func rendererUnavailable(cause error) error {
	return &UnavailableError{Code: CodeRendererUnavailable, Err: cause}
}

// The codes of a template's layout, its assets and its rendering.
const (
	CodeTemplateNameInvalid     = "template_name_invalid"
	CodeTemplateSourceInvalid   = "template_source_invalid"
	CodeLayoutSizeInvalid       = "layout_size_invalid"
	CodeLayoutOrientation       = "layout_orientation_invalid"
	CodeLayoutColorInvalid      = "layout_color_invalid"
	CodeLayoutElementCount      = "layout_element_count"
	CodeLayoutElementID         = "layout_element_id_invalid"
	CodeLayoutElementKind       = "layout_element_kind_unknown"
	CodeLayoutOutOfBounds       = "layout_element_out_of_bounds"
	CodeLayoutElementStyle      = "layout_element_style_invalid"
	CodeLayoutTextTooLong       = "layout_text_too_long"
	CodeLayoutImageMissing      = "layout_image_missing"
	CodeLayoutRecipientMissing  = "layout_recipient_name_missing"
	CodeLayoutNotVerifiable     = "layout_not_verifiable"
	CodeLayoutPlacementInvalid  = "layout_background_placement_invalid"
	CodeBackgroundSizeUnknown   = "background_size_unknown"
	CodeAssetEmpty              = "asset_empty"
	CodeAssetTooLarge           = "asset_too_large"
	CodeAssetTypeUnsupported    = "asset_type_unsupported"
	CodeAssetStorageUnavailable = "asset_storage_unavailable"
	CodeBackgroundPDFUnreadable = "background_pdf_unreadable"
	CodeBackgroundPDFTooLarge   = "background_pdf_too_large"
	CodeBackgroundPDFPages      = "background_pdf_pages"
	CodeBackgroundPDFEncrypted  = "background_pdf_encrypted"
	// Background text conversion (docs/certificate-template-errors.md):
	// nothing convertible chosen, the chosen text not removed from the
	// PDF, or a PDF with no text at all (outlines, a picture).
	CodeBackgroundTextSelectionEmpty = "background_text_selection_empty"
	CodeBackgroundTextStripFailed    = "background_text_strip_failed"
	CodeBackgroundPDFNoText          = "background_pdf_no_text"
	CodeRendererUnavailable          = "renderer_unavailable"
	// CodePDFToolsUnavailable is pdf-tools not set up (PDF_TOOLS_URL),
	// unreachable or failing on its side (503, UnavailableError).
	CodePDFToolsUnavailable = "pdf_tools_unavailable"
	CodeRenderFailed        = "render_failed"
	// CodeTemplateEventScoped is an Event template bound to another scope
	// or another Event (400); CodeTemplateEventExists a second Event
	// template for an Event (409, EventTemplateExistsError).
	CodeTemplateEventScoped = "template_event_scoped"
	CodeTemplateEventExists = "template_event_exists"
	// The stores and queues core may run without (503, notSetUp): the
	// templates and bindings, the fonts, the issuance queue, the stored
	// certificate PDFs and the certificate mail queue.
	CodeTemplatesUnavailable = "certificate_templates_unavailable"
	CodeFontsUnavailable     = "certificate_fonts_unavailable"
	CodeQueueUnavailable     = "certificate_queue_unavailable"
	CodeStorageUnavailable   = "certificate_storage_unavailable"
	CodeMailUnavailable      = "certificate_mail_unavailable"
	// CodeResendRateLimited is one certificate sent again too often (429,
	// ErrResendLimited, ErrResendDailyLimited).
	CodeResendRateLimited = "certificate_resend_rate_limited"
)
