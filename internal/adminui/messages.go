package adminui

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/adminweb"
)

// msgSignIn is the neutral instruction for an absent or expired session (ISSUE-128).
const msgSignIn = "Sign in to continue."

// requestWriter lets the document renderer see the request that produced a refusal, through the
// same Unwrap chain the language writer uses, so error documents need no extra call-site argument.
type requestWriter struct {
	http.ResponseWriter
	req *http.Request
}

func (w requestWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// requestOf returns the request attached by ServeHTTP, or nil outside a handler.
func requestOf(w http.ResponseWriter) *http.Request {
	for w != nil {
		if rw, ok := w.(requestWriter); ok {
			return rw.req
		}
		next, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = next.Unwrap()
	}
	return nil
}

// adminMessages contains only fixed diagnostics owned by the server.
var adminMessages = map[string]string{
	adminweb.AlbumMergeReceiptMessage:                                     "admin.message.album_merge_linked_receipts",
	"Select a valid source order with each source exactly once.":          "admin.settings.order_invalid",
	"Sign in to continue.":                                                "admin.message.sign_in_to_continue",
	msgRuleInvalid:                                                        "admin.rules.error_invalid",
	msgRuleLimit:                                                          "admin.rules.error_limit",
	"Your account does not have permission to access this page.":          "admin.message.page_forbidden",
	"This profile or page is unavailable.":                                "ui.this_profile_or_page_is_unavailable",
	"cannot issue a token for your own account":                           "admin.message.cannot_issue_a_token_for_your_own_account",
	"the last administrator cannot be removed or demoted":                 "admin.message.last_administrator_required",
	"image must be JPEG, PNG or static WebP":                              "admin.message.image_must_be_jpeg_png_or_static_webp",
	"check form fields":                                                   "admin.message.check_form_fields",
	"invalid request":                                                     "admin.message.invalid_request",
	"authenticated session required":                                      "admin.message.authenticated_session_required",
	"request forbidden":                                                   "admin.message.request_forbidden",
	"item not found":                                                      "admin.message.item_not_found",
	"POST required":                                                       "admin.message.post_required",
	"data changed; refresh and try again":                                 "admin.message.data_changed_refresh_and_try_again",
	"form exceeds its limit":                                              "admin.message.form_exceeds_its_limit",
	"image processing is busy; try again":                                 "admin.message.image_processing_is_busy_try_again",
	"operation failed":                                                    "admin.message.operation_failed",
	"relay validation unavailable":                                        "admin.message.relay_validation_unavailable",
	"Invalid username or password.":                                       "admin.message.invalid_username_or_password",
	"Use between 8 and 72 characters.":                                    "admin.account.error_password_invalid",
	"The current password is not correct.":                                "admin.account.error_password_wrong",
	"The password and confirmation do not match.":                         "admin.account.error_password_mismatch",
	"This page expired or was opened in another tab. Try again.":          "admin.message.page_expired",
	"Profile created, but the photo could not be saved. Retry in Avatar.": "admin.message.profile_created_but_the_photo_could_not_be_saved_retry_in_avatar",
	"Profile created with an initial key.":                                "admin.message.profile_created_with_an_initial_key",
	"Profile deleted; the shared catalog remains.":                        "admin.message.profile_deleted_the_shared_catalog_remains",
	"Relay saved and turned on.":                                          "admin.relay.saved",
	"Relay turned off; its configuration was kept.":                       "admin.relay.turned_off",
	"Relay deleted; no listens are sent.":                                 "admin.relay.deleted",
	"Relay connection successful; configuration was not changed.":         "admin.message.relay_connection_successful_configuration_was_not_changed",
	"Changes saved.":                                                      "admin.message.changes_saved",
	msgMergeUndone:                                                        "admin.message.merge_undone",
	msgMergeChanged:                                                       "admin.message.merge_changed",
	msgMergeNotFound:                                                      "admin.message.merge_not_found",
	"Listen added.":                                                       "admin.message.listen_added",
	"This listen already exists.":                                         "admin.message.this_listen_already_exists",
	"Listen deleted.":                                                     "admin.message.listen_deleted",
	"This local time occurs twice. Specify the UTC offset.":               "admin.message.this_local_time_occurs_twice_specify_the_utc_offset",
	"This MusicBrainz ID already belongs to another recording. Review a merge into it instead.": "admin.message.this_musicbrainz_id_already_belongs_to_another_recording",
	"This recording is shared with other tracks. Separate this track first.":                    "admin.message.this_recording_is_shared_separate_this_track_first",
	"Configuration is unavailable.": "admin.message.configuration_is_unavailable",
	"Configuration could not be read. Check the configuration file and try again.": "admin.message.configuration_could_not_be_read_check_the_configuration_file_and_try_again",
	"Configuration state is temporarily unavailable. Your draft is shown below.":   "admin.message.configuration_state_is_temporarily_unavailable_your_draft_is_shown_below",
	"Enter a valid Subsonic URL and parameters before testing.":                    "admin.message.enter_a_valid_subsonic_url_and_parameters_before_testing",
	"Subsonic connection could not be validated. Check the server and parameters.": "admin.message.subsonic_connection_could_not_be_validated_check_the_server_and_parameters",
	"Subsonic connection succeeded. The draft has not been saved.":                 "admin.message.subsonic_connection_succeeded_the_draft_has_not_been_saved",
	"Configuration could not be read. Your draft is shown below.":                  "admin.message.configuration_could_not_be_read_your_draft_is_shown_below",
	"Connection succeeded.":              "admin.enrichment.connection_ok",
	"Connection could not be validated.": "admin.enrichment.connection_failed",
	"Configuration was saved, but metadata sources could not be applied. Restart to retry.":                     "admin.enrichment.sync_failed",
	"Configuration saved. The running server already uses the effective values.":                                "admin.message.configuration_saved_the_running_server_already_uses_the_effective_values",
	"No configuration changes to save.":                                                                         "admin.message.no_configuration_changes_to_save",
	"Configuration saved. Restart TuneTrail to apply effective changes.":                                        "admin.message.configuration_saved_restart_tunetrail_to_apply_effective_changes",
	"The configuration was saved, but its durability could not be confirmed. Check the file before continuing.": "admin.message.the_configuration_was_saved_but_its_durability_could_not_be_confirmed_check_the_file_before_continuing",
	"Configuration could not be saved. Your draft is shown below.":                                              "admin.message.configuration_could_not_be_saved_your_draft_is_shown_below",
	"A setting is now controlled by an environment variable. Your draft is preserved; reload before saving.":    "admin.message.a_setting_is_now_controlled_by_an_environment_variable_your_draft_is_preserved_reload_before_saving",
	"Configuration changed in another session. Your draft is preserved; reload and reconcile it before saving.": "admin.message.configuration_changed_in_another_session_your_draft_is_preserved_reload_and_reconcile_it_before_saving",
	"This configuration format cannot be edited here without losing formatting. Edit the file manually.":        "admin.message.this_configuration_format_cannot_be_edited_here_without_losing_formatting_edit_the_file_manually",
	"The configuration file cannot be written. Check file and directory permissions.":                           "admin.message.the_configuration_file_cannot_be_written_check_file_and_directory_permissions",
	"The configuration path is not a writable regular file.":                                                    "admin.message.the_configuration_path_is_not_a_writable_regular_file",
	" Saved and running values are temporarily unavailable.":                                                    "admin.message.saved_and_running_values_are_temporarily_unavailable",
	"Enter a valid IANA application time zone, or leave it empty for automatic selection.":                      "admin.message.enter_a_valid_iana_application_time_zone_or_leave_it_empty_for_automatic_selection",
	"The official MusicBrainz server requires a rate limit of 1.":                                               "admin.message.the_official_musicbrainz_server_requires_a_rate_limit_of_1",
	"Enter a positive whole-number MusicBrainz rate limit.":                                                     "admin.message.enter_a_positive_whole_number_musicbrainz_rate_limit",
	"Enter a valid MusicBrainz base URL without a query string.":                                                "admin.message.enter_a_valid_musicbrainz_base_url_without_a_query_string",
	"Enter both the Subsonic URL and parameters, or leave both empty.":                                          "admin.message.enter_both_the_subsonic_url_and_parameters_or_leave_both_empty",
	"Enter a valid Subsonic base URL without a query string.":                                                   "admin.message.enter_a_valid_subsonic_base_url_without_a_query_string",
	"Check the Subsonic parameters: provide apiKey, or u and either p or t and s.":                              "admin.message.check_the_subsonic_parameters_provide_apikey_or_u_and_either_p_or_t_and_s",
	"Use the Subsonic API key alone: remove u, p, t and s from the parameters.":                                 "admin.message.use_the_subsonic_api_key_alone_remove_u_p_t_and_s_from_the_parameters",
	"Select a supported log level.":                                                                             "admin.message.select_a_supported_log_level",
	"Some settings are invalid. Check the values and their combinations.":                                       "admin.message.some_settings_are_invalid_check_the_values_and_their_combinations",
	"too many requests": "admin.message.too_many_requests",

	"Invalid time zone. Use an IANA name such as America/Sao_Paulo.": "admin.listen.invalid_timezone",

	"This account cannot access administration. Sign out to use another account.": "admin.message.account_cannot_access_administration",
}
