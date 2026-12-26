package decision

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"

	"go.yaml.in/yaml/v3"
)

// Row is an ordered selector. Empty fields match any value. Final is a
// pointer to distinguish false from a wildcard. One mode column applies.
type Row struct {
	ID         string `yaml:"id"`
	Source     string `yaml:"source"`
	Lane       string `yaml:"lane,omitempty"`
	Class      string `yaml:"class,omitempty"`
	Certainty  string `yaml:"certainty,omitempty"`
	Reach      string `yaml:"reach,omitempty"`
	Severity   string `yaml:"severity,omitempty"`
	Final      *bool  `yaml:"final,omitempty"`
	Deployment string `yaml:"deployment,omitempty"`
	Tier       string `yaml:"tier,omitempty"`
	Enforce    Action `yaml:"enforce"`
	Monitor    Action `yaml:"monitor"`
	Off        Action `yaml:"off"`
	// NoReview replaces a hold in a lane that cannot bind a confirmation.
	NoReview Action `yaml:"no_review,omitempty"`
	// Inconclusive applies when Jev scored an unlocked action without
	// reaching a decision. Empty records it. An outage always records.
	Inconclusive Action `yaml:"inconclusive,omitempty"`
}

var label = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

// LoadRows decodes exactly one ordered list, rejecting typos, duplicate
// identities and incomplete mode columns before the table can be used.
func LoadRows(data []byte) ([]Row, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var list []Row
	if err := decoder.Decode(&list); err != nil {
		return nil, err
	}
	if len(list) == 0 || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("decision table must be one nonempty list")
	}
	seen := make(map[string]bool, len(list))
	for i, r := range list {
		if !label.MatchString(r.ID) || seen[r.ID] || !label.MatchString(r.Source) ||
			strength[r.Enforce] == 0 || strength[r.Monitor] == 0 || strength[r.Off] == 0 ||
			r.NoReview != "" && strength[r.NoReview] == 0 ||
			r.Inconclusive != "" && r.Inconclusive != Warn && r.Inconclusive != RecordOnly {
			return nil, fmt.Errorf("invalid or duplicate decision row %d", i+1)
		}
		seen[r.ID] = true
		for _, v := range []string{r.Class, r.Severity, r.Certainty, r.Reach, r.Deployment, r.Tier, r.Lane} {
			if v != "" && !label.MatchString(v) {
				return nil, fmt.Errorf("invalid selector in decision row %d", i+1)
			}
		}
	}
	return list, nil
}

func (r Row) matches(in Input, f Finding) bool {
	return r.Source == f.Source && (r.Class == "" || r.Class == f.Class) &&
		(r.Lane == "" || r.Lane == in.Lane) && (r.Final == nil || *r.Final == f.Final) &&
		(r.Certainty == "" || r.Certainty == f.Certainty) && (r.Reach == "" || r.Reach == f.Reach) &&
		(r.Severity == "" || r.Severity == f.Severity) && (r.Deployment == "" || r.Deployment == in.Deployment) &&
		(r.Tier == "" || r.Tier == in.Tier)
}
