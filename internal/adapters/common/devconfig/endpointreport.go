package devconfig

import "os"

// EndpointReport describes URL sources without opening credential files.
// A stored identity must still pass enrollment verification at use.
type EndpointReport struct {
	Endpoints
	CoreSource, BackendSource Source
	Explicit                  bool
}

func ReportEndpoints(cfg DevConfig) (EndpointReport, error) {
	explicit := explicitWorkload()
	enrolling := !explicit && cfg.AgentID == ""
	var dest Endpoints
	var err error
	if enrolling {
		dest, err = EnrollmentEndpoints(cfg)
	} else {
		dest, err = runtimeEndpoints(cfg)
	}
	if err != nil {
		return EndpointReport{}, err
	}
	m := cachedManaged()
	source := func(key, variable, user, policy string) Source {
		switch {
		case m.locked[key]:
			return SourceManaged
		case explicit && os.Getenv(variable) != "":
			return SourceEnv
		case !explicit && user != "":
			return SourceUser
		case (explicit || enrolling) && policy != "":
			return SourceManagedDefault
		default:
			return SourceDefault
		}
	}
	return EndpointReport{Endpoints: dest, Explicit: explicit,
		CoreSource:    source("base_url", EnvBaseURL, cfg.BaseURL, m.cfg.BaseURL),
		BackendSource: source("backend_url", EnvBackendURL, cfg.BackendURL, m.cfg.BackendURL)}, nil
}
