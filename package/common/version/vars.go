package version

// Build information, set with -ldflags "-X ...version.Version=1.2.3".
var (
	AppName   = ""
	Version   = ""
	Commit    = ""
	Branch    = ""
	BuildTime = ""
)
