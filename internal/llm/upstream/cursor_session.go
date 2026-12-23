package upstream

const (
	// CursorSafeStoragePrefix marks a Cursor login still encrypted at rest by the
	// desktop app: pasting it gives a token that is not one.
	CursorSafeStoragePrefix = "cursor-safe-storage:"
	// CursorRefreshPrefix marks a refresh token a Cursor session issued.
	CursorRefreshPrefix = "session_rt_"
)
