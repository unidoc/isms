// Settings the server registers but a dedicated screen owns, so the generic
// Admin > Settings list must not show them as editable rows.
//   risk_categories, risk_custom_fields  edited in the Risk group's editors
//   branding_logo_active                 set by the logo upload and remove; a
//                                        hand-edited value would only be ignored
export const HIDDEN_SETTING_KEYS = new Set(['risk_categories', 'risk_custom_fields', 'branding_logo_active'])
