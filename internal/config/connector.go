package config

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"

	"github.com/sowerchurch/sower-ai-factory/internal/jira"
	"github.com/sowerchurch/sower-ai-factory/internal/multica"
	"github.com/sowerchurch/sower-ai-factory/internal/store"
)

type Connector struct {
	Jira    jira.Config    `json:"jira"`
	Multica multica.Config `json:"multica"`
}

func LoadConnector(path string) (Connector, error) {
	var cfg Connector
	if err := store.SafePath(path); err != nil {
		return cfg, errors.New("invalid config path")
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, errors.New("cannot open config file")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return cfg, errors.New("config must be a regular file under 1 MiB")
	}
	d := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	d.DisallowUnknownFields()
	if err = d.Decode(&cfg); err != nil {
		return Connector{}, errors.New("invalid connector config JSON")
	}
	if reflect.DeepEqual(cfg.Jira, jira.Config{}) || reflect.DeepEqual(cfg.Multica, multica.Config{}) {
		return Connector{}, errors.New("config must contain Jira and Multica objects")
	}
	var extra any
	if err = d.Decode(&extra); err != io.EOF {
		return Connector{}, errors.New("config must contain exactly one JSON object")
	}
	return cfg, nil
}
