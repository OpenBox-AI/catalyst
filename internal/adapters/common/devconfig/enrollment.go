package devconfig

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// RequireEnrollment is installed alongside the protected generation store at
// process startup. File-only platforms rely on administrator endpoint locks.
var RequireEnrollment bool

const DeploymentKey = "deployment"
const loginReceipt = "OPENBOX_LOGIN_RECEIPT"

var ErrEnrollment = errors.New("deployment or identity is unverified; run openbox auth and enroll the tool again")

func fingerprint(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:", len(p))
		h.Write([]byte(p))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

type Deployment struct {
	Endpoints
	Organization string
	Seal         string
}

func (d Deployment) Item(path string) weakening.Item {
	return weakening.Item{Scope: sealScope(path), Key: DeploymentKey, New: fmt.Sprintf("organization %q, Core %q, backend %q", d.Organization, d.Core, d.Backend), NewSeal: d.Seal, Lowers: true}
}

func verified(i weakening.Item) bool {
	var v weakening.View
	return v.Check(i.Scope, i.Key, i.New, i.NewSeal) == nil
}

func CurrentDeployment() (Deployment, error) {
	p, err := DevConfigPathFor("")
	if err != nil {
		return Deployment{}, err
	}
	cfg, err := Load(p)
	if err != nil {
		return Deployment{}, err
	}
	dest, err := StoredEndpoints(cfg)
	if err != nil {
		return Deployment{}, err
	}
	d := Deployment{dest, cfg.Organization, cfg.Seals[DeploymentKey]}
	if RequireEnrollment && !verified(d.Item(p)) {
		return Deployment{}, ErrEnrollment
	}
	return d, nil
}

func (d Deployment) loginFields(token string) []string {
	return []string{d.Seal, fingerprint(token)}
}

// SaveLogin signs only a fresh login or the result of a verified rotation.
// Never derive the deployment from disk after a network exchange.
func (d Deployment) SaveLogin(path, token string, remove ...string) error {
	values := map[string]string{EnvLoginRefreshToken: token}
	if RequireEnrollment {
		current, err := CurrentDeployment()
		if err != nil || current != d {
			return ErrEnrollment
		}
		sig, err := approvalsig.Seal("deployment.login", d.loginFields(token))
		if err != nil {
			return err
		}
		values[loginReceipt] = sig
	}
	return WriteEnvFile(path, values, remove...)
}

func (d Deployment) CheckLogin(values map[string]string) error {
	if RequireEnrollment && approvalsig.Check("deployment.login", d.loginFields(values[EnvLoginRefreshToken]), values[loginReceipt]) != nil {
		return ErrEnrollment
	}
	return nil
}

func LoginFor(backend, org string) (Deployment, string, error) {
	d, err := CurrentDeployment()
	if err != nil {
		return d, "", err
	}
	if d.Backend != backend || d.Organization != "" && d.Organization != org {
		return d, "", ErrEnrollment
	}
	p, err := OrgEnvFilePath()
	if err != nil {
		return d, "", err
	}
	kv, err := ParseEnvFile(p)
	if err == nil && kv[EnvLoginRefreshToken] != "" {
		err = d.CheckLogin(kv)
	}
	if err != nil {
		return d, "", err
	}
	return d, kv[EnvLoginRefreshToken], nil
}

func (d Deployment) workload(path, tool string, cfg DevConfig, c Credentials) (weakening.Item, error) {
	dest, err := StoredEndpoints(cfg)
	if err != nil || dest != d.Endpoints || c.AgentID == "" || c.APIKey == "" || c.WorkloadPrivateKey == "" {
		return weakening.Item{}, ErrEnrollment
	}
	i := d.Item(path)
	i.NewSeal = cfg.Seals[DeploymentKey]
	i.New += fmt.Sprintf(", tool %q, agent %q, identity %s", tool, c.AgentID, fingerprint(d.Seal, c.APIKey, c.WorkloadPrivateKey))
	return i, nil
}

func (d Deployment) WorkloadItem(tool string) (weakening.Item, error) {
	path, err := DevConfigPathFor(tool)
	if err != nil {
		return weakening.Item{}, err
	}
	cfg, err := Load(path)
	if err != nil {
		return weakening.Item{}, err
	}
	p, err := EnvFilePathFor(tool)
	if err != nil {
		return weakening.Item{}, err
	}
	kv, err := ParseEnvFile(p)
	if err != nil {
		return weakening.Item{}, err
	}
	return d.workload(path, tool, cfg, Credentials{AgentID: cfg.AgentID, APIKey: kv[EnvAPIKeyDirect], WorkloadPrivateKey: kv[EnvWorkloadPrivateKey]})
}

// DeliveryBindingFor stamps capture records without opening credential files.
// Delivery separately verifies the seal against the actual secret material.
func DeliveryBindingFor(tool string) (string, error) {
	if explicitWorkload() {
		dest, err := runtimeEndpoints(DevConfig{})
		if err != nil {
			return "", err
		}
		return fingerprint("environment", tool, dest.Core, dest.Backend, os.Getenv(EnvAgentID), os.Getenv(EnvAPIKeyDirect), os.Getenv(EnvWorkloadPrivateKey)), nil
	}
	p, err := DevConfigPathFor(tool)
	if err != nil {
		return "", err
	}
	cfg, err := Load(p)
	if err != nil {
		return "", err
	}
	dest, err := runtimeEndpoints(cfg)
	if err != nil {
		return "", err
	}
	if RequireEnrollment && cfg.Seals[DeploymentKey] == "" {
		return "", ErrEnrollment
	}
	return fingerprint("store", tool, dest.Core, dest.Backend, cfg.AgentID, cfg.Seals[DeploymentKey]), nil
}
