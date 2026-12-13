package oauth

const (
	GoogleSheetsMCPProvider      = "google_sheets_mcp"
	GoogleSheetsMCPReadOnlyScope = "https://www.googleapis.com/auth/spreadsheets.readonly"
	GoogleTasksMCPProvider       = "google_tasks_mcp"
	GoogleTasksMCPReadOnlyScope  = "https://www.googleapis.com/auth/tasks.readonly"
)

func googleWorkspaceMCPReadScope(id string) string {
	switch id {
	case GoogleDriveMCPProvider:
		return GoogleDriveMCPReadOnlyScope
	case GoogleGmailMCPProvider:
		return GoogleGmailMCPReadOnlyScope
	case GoogleSheetsMCPProvider:
		return GoogleSheetsMCPReadOnlyScope
	case GoogleTasksMCPProvider:
		return GoogleTasksMCPReadOnlyScope
	default:
		return ""
	}
}

func googleWorkspaceMCPProvider(id string) bool {
	return id == GoogleCalendarMCPProvider || googleWorkspaceMCPReadScope(id) != ""
}
