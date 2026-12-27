package capability

// safety: redaction matches these prefixes, so keep the ones earlier releases issued; callers may still present them.
var credentialPrefixes = []string{ControllerPrefix, NodeHostPrefix, "swd_", "swr_", "swu_", "swc_", "sws_", "swt_"}
