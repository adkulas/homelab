package shelfarr

import "github.com/adkulas/homelab/internal/contractmodel"

func ConfigurationContract() []contractmodel.Setting {
	token := contractmodel.Secret("hardcover.apiToken", "Optional Hardcover API token", "selected Stack Instance Environment SOPS document#hardcover.apiToken", "reconcile", "verify")
	token.Description = "When supplied, apply sets the shared Discover token through Shelfarr's authenticated settings. If absent, apply leaves the Shelfarr token field alone. Plan observes whether there is a saved token and apply compares its value."
	return []contractmodel.Setting{
		contractmodel.Derived("acquisition.sources", "Approved Prowlarr torrent sources", "selected Environment Prowlarr and spec.acquisition.publicTorrentSources", "Shelfarr queries only enabled approved public torrent definitions. An empty or unavailable scope cannot widen a search.", "render", "reconcile"),
		contractmodel.SensitiveDerived("acquisition.prowlarrKey", "Prowlarr API credential", "selected Environment Prowlarr application state", "Apply writes the API key through authenticated Shelfarr settings.", "Re-run apply after changing the Prowlarr API key.", "reconcile"),
		contractmodel.SensitiveDerived("acquisition.downloadClient", "Books qBittorrent credentials", "selected Environment SOPS document#qbittorrent", "Apply reconciles one Media Stack Books client with the shared books category in the Gluetun network namespace.", "Re-run apply after changing qBittorrent credentials.", "reconcile"),
		contractmodel.Fixed("requests.retryLimit", "Missing release retry limit", 10, "Shelfarr makes up to ten retries before flagging a missing release for operator review.", "reconcile", "verify"),
		contractmodel.Fixed("requests.retryBaseHours", "Missing release retry base delay", 24, "Shelfarr doubles the wait between retries from a base of 24 hours.", "reconcile"),
		contractmodel.Fixed("requests.retryMaxDays", "Missing release retry delay cap", 7, "The retry delay is capped at seven days.", "reconcile"),
		contractmodel.Fixed("requests.releaseSelection", "Automatic release selection", "one eligible torrent with confidence >= 90 and at least one seeder", "Multiple eligible releases and uncertain matches require operator review. Requests with no releases schedule a retry.", "reconcile", "verify"),
		contractmodel.Fixed("acquisition.directProviders", "Direct book sources", false, "Media Stack requests acquire books through approved Prowlarr torrents.", "render", "reconcile"),
		contractmodel.Fixed("import.mode", "Completed download import mode", "hardlink", "Shelfarr preserves the original torrent and copies when it cannot hardlink.", "reconcile", "verify"),
		contractmodel.Fixed("import.ebook-template", "Acquired ebook layout", "{author}/{title}", "Separates completed Shelfarr EPUBs from manual owned EPUBs placed directly in ready.", "reconcile"),
		contractmodel.Fixed("import.ebook", "Acquired ebook output", "/data/books/ebooks/ready", "Completed EPUBs are published from the ready directory into Calibre’s watched inbox.", "reconcile"),
		contractmodel.Fixed("import.audiobook", "Audiobook import", "/data/books/audiobooks/{author}/{series/}{title}", "Shelfarr hardlinks completed audio where possible and preserves the torrent source. Audiobookshelf scans the shared library.", "render", "reconcile", "verify"),

		contractmodel.SensitiveDerived("household.username", "Household administrator username", "selected Stack Instance Environment SOPS document#bookAdmin.username", "Apply uses the configured username for the local administrator and renames the original household account in place. Without this field, the username is household.", "Use lowercase letters, digits or underscores. Additional accounts are managed in Shelfarr.", "initialize", "reconcile", "verify"),
		contractmodel.Fixed("household.displayName", "Initial household display name", "Household", "Shelfarr uses this display name when apply creates the household account.", "initialize"),
		contractmodel.SensitiveDerived("household.password", "Household password", "selected Stack Instance Environment SOPS document#jellyfin.password", "Apply uses the existing household password to initialize Shelfarr and sign in to reconcile settings.", "Keep the Shelfarr household password in sync with the selected Environment credential.", "initialize", "reconcile", "verify"),
		contractmodel.Fixed("search.openLibrary", "Open Library search", true, "Title and author search is available without Hardcover.", "reconcile", "verify"),
		contractmodel.Fixed("search.providerMode", "Metadata provider mode", "auto", "Shelfarr searches enabled metadata providers, including Open Library.", "reconcile", "verify"),
		contractmodel.Fixed("requests.immediateSearch", "Start request searches immediately", true, "Shelfarr queues a search when a user submits a request, without an approval step.", "reconcile", "verify"),
		contractmodel.Fixed("hardcover.enabled", "Enable shared Hardcover", true, "Apply enables Hardcover when the selected Environment supplies a token. Without a token, apply preserves the setting.", "reconcile", "verify"),
		token,
	}
}
