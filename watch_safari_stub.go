//go:build !darwin

package apply

func launchSafariHUD(hudWindowConfig) bool {
	return false
}
