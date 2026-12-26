package rex

import "github.com/tenfyzhong/agenta/internal/config"

func configuredRexExecutable() (string, error) {
	settings, err := config.Load()
	return settings.RexBin, err
}
