package fleet

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

type profileInput struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *Service) profiles(ctx context.Context) ([]Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, revision, paused, (SELECT COUNT(*) FROM machines WHERE profile_id=profiles.id)
		FROM profiles ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	records := make([]profileRecord, 0)
	for rows.Next() {
		var p profileRecord
		if err := rows.Scan(&p.ID, &p.Name, &p.revision, &p.Paused, &p.MachineCount); err != nil {
			_ = rows.Close()
			return nil, err
		}
		records = append(records, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	profiles := make([]Profile, 0, len(records))
	for _, p := range records {
		credentials, err := s.keys.get(ctx, s.db, "profile:"+p.ID, p.revision)
		if err != nil {
			return nil, err
		}
		p.Username = credentials.Username
		profiles = append(profiles, p.Profile)
	}
	return profiles, nil
}

func (s *Service) saveProfile(ctx context.Context, actor, id string, input profileInput) (Profile, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 120 {
		return Profile{}, badRequest("enter a shared AMT login name")
	}
	credentials := login{Username: strings.TrimSpace(input.Username), Password: input.Password}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()

	var p profileRecord
	var duplicate string
	err = tx.QueryRowContext(ctx, "SELECT id FROM profiles WHERE id<>? AND name=?", id, name).Scan(&duplicate)
	if err == nil {
		return Profile{}, conflict("a shared login already uses that name")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Profile{}, err
	}

	now := s.now()
	action := "create-profile"
	switch {
	case id == "":
		id, err = randomID()
		if err != nil {
			return Profile{}, err
		}
		if !validLogin(credentials) {
			return Profile{}, badRequest("enter a username and password")
		}
		p = profileRecord{Profile: Profile{ID: id}, revision: 1}
		if _, err := tx.ExecContext(ctx, "INSERT INTO profiles(id, name, revision) VALUES(?, ?, 1)", id, name); err != nil {
			return Profile{}, err
		}
		if err := s.keys.put(ctx, tx, "profile:"+p.ID, p.revision, credentials); err != nil {
			return Profile{}, err
		}
	default:
		action = "update-profile"
		p, err = lookupProfile(ctx, tx, id)
		if err != nil {
			return Profile{}, err
		}
		current, err := s.keys.get(ctx, tx, "profile:"+p.ID, p.revision)
		if err != nil {
			return Profile{}, err
		}
		if credentials.Username == "" {
			credentials.Username = current.Username
		}
		if credentials.Password == "" {
			credentials.Password = current.Password
		}
		if !validLogin(credentials) {
			return Profile{}, badRequest("enter a valid AMT username and password")
		}
		if current != credentials {
			action = "replace-profile-login"
			machines, err := loadMachines(ctx, tx, "SELECT state FROM machines WHERE profile_id=?", id)
			if err != nil {
				return Profile{}, err
			}
			for _, m := range machines {
				if job, busy := s.jobs[m.ID]; busy && job.mutation {
					return Profile{}, conflict("wait for the current machine operation to finish before replacing the shared login")
				}
				m.Revision++
				invalidate(&m, now)
				if err := saveMachine(ctx, tx, m); err != nil {
					return Profile{}, err
				}
			}
			p.revision++
			p.paused = false
			if err := s.keys.put(ctx, tx, "profile:"+p.ID, p.revision, credentials); err != nil {
				return Profile{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE profiles SET name=?, revision=?, paused=? WHERE id=?", name, p.revision, p.paused, id); err != nil {
			return Profile{}, err
		}
	}
	if err := audit(ctx, tx, now, actor, id, action, "success"); err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, err
	}
	p.Name = name
	p.Username = credentials.Username
	p.Paused = p.paused
	s.signal()
	return p.Profile, nil
}

func (s *Service) removeProfile(ctx context.Context, actor, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := lookupProfile(ctx, tx, id)
	if err != nil {
		return err
	}
	if p.MachineCount != 0 {
		return conflict("switch the affected machines to another login before deleting this profile")
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM profiles WHERE id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM credentials WHERE id=?", "profile:"+id); err != nil {
		return err
	}
	if err := audit(ctx, tx, s.now(), actor, id, "delete-profile", "success"); err != nil {
		return err
	}
	return tx.Commit()
}
