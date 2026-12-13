package health

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/EmpiresHQ/tara-broker/mvp/internal/actors"
)

func init() {
	actors.Register("health", func() (actors.Source, error) {
		c, err := Open("health")
		if err != nil {
			return nil, err
		}
		return &actorSource{c: c}, nil
	})
}

type actorSource struct{ c *Client }

type currentUser struct {
	IDCode              string   `json:"idCode"`
	Name                string   `json:"name"`
	RepresentationTypes []string `json:"representationTypes"`
}

func (s *actorSource) Active(ctx context.Context) (actors.Actor, error) {
	raw, err := s.c.CurrentUser(ctx)
	if err != nil {
		return actors.Actor{}, err
	}
	var u currentUser
	if err := json.Unmarshal(raw, &u); err != nil {
		return actors.Actor{}, err
	}
	rel := ""
	if len(u.RepresentationTypes) > 0 {
		rel = u.RepresentationTypes[0]
	}
	return actors.Actor{ID: u.IDCode, Name: u.Name, Kind: actors.KindPerson, Relation: rel, Active: true, Switchable: true}, nil
}

func (s *actorSource) Actors(ctx context.Context) ([]actors.Actor, error) {
	self, err := s.Active(ctx)
	if err != nil {
		return nil, err
	}
	out := []actors.Actor{self}

	raw, err := s.c.Representatives(ctx)
	if err != nil {
		return nil, fmt.Errorf("list representatives: %w", err)
	}
	var wire struct {
		Result []struct {
			ID struct {
				Root      string `json:"root"`
				Extension string `json:"extension"`
			} `json:"id"`
			GivenName  string   `json:"givenName"`
			FamilyName string   `json:"familyName"`
			IDCode     string   `json:"idCode"`
			Types      []string `json:"types"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("parse representatives: %w", err)
	}
	for _, r := range wire.Result {
		id := r.IDCode
		if id == "" {
			id = r.ID.Extension
		}
		rel := ""
		if len(r.Types) > 0 {
			rel = r.Types[0]
		}
		// MOTHER*/FATHER* are relations of the active subject (who represents
		// them), not people the session may switch to: the portal answers 404
		// on the PUT. Mark them so a caller does not try.
		switchable := !strings.HasPrefix(rel, "MOTHER") && !strings.HasPrefix(rel, "FATHER")
		out = append(out, actors.Actor{
			ID: id, Name: r.GivenName + " " + r.FamilyName, Kind: actors.KindPerson,
			Relation: rel, Switchable: switchable,
		})
	}
	return out, nil
}

func (s *actorSource) Activate(ctx context.Context, id string) error {
	return s.c.Switch(ctx, id)
}
