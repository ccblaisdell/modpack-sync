package desktop

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ccblaisdell/modpack-sync/internal/client"
)

// Limits on what a pack page stores, matching the server's own checks.
const (
	maxDescriptionChars = 4000
	maxCommentChars     = 1000
)

// packPageTimeout bounds each server call the pack page makes.
const packPageTimeout = 15 * time.Second

// PackPage is what the pack page shows for a shared pack. Author is this PC's
// name, which the UI uses to decide which comments this PC may delete.
type PackPage struct {
	Community client.Community        `json:"community"`
	Changelog []client.ChangelogEntry `json:"changelog"`
	Author    string                  `json:"author"`
}

// inputError is a problem with what the UI sent, or with this PC's setup, as
// opposed to a failure talking to the server. The UI answers it with 400.
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

func badInput(msg string) error { return &inputError{msg: msg} }

// requireToken refuses the writes a PC without a publish token cannot make.
func (s *Service) requireToken() error {
	if s.opts.Config.PublishToken == "" {
		return badInput("this PC has no publish token; add publish_token to config.json")
	}
	return nil
}

// PackPage loads a shared pack's description, comments and changelog.
func (s *Service) PackPage(ctx context.Context, packID string) (PackPage, error) {
	packID = strings.TrimSpace(packID)
	if packID == "" {
		return PackPage{}, badInput("pack_id is required")
	}
	ctx, cancel := context.WithTimeout(ctx, packPageTimeout)
	defer cancel()
	com, err := s.cli.Community(ctx, packID)
	if err != nil {
		return PackPage{}, fmt.Errorf("cannot load this pack from the Pack Share server: %w", err)
	}
	log, err := s.cli.Changelog(ctx, packID)
	if err != nil {
		return PackPage{}, fmt.Errorf("cannot load this pack's changelog from the Pack Share server: %w", err)
	}
	if com.Comments == nil {
		com.Comments = []client.Comment{}
	}
	if log == nil {
		log = []client.ChangelogEntry{}
	}
	return PackPage{Community: com, Changelog: log, Author: s.author()}, nil
}

// SetPackDescription replaces a shared pack's description, signed with this PC's
// name. Empty text clears it.
func (s *Service) SetPackDescription(ctx context.Context, packID, text string) (client.Description, error) {
	if err := s.requireToken(); err != nil {
		return client.Description{}, err
	}
	packID = strings.TrimSpace(packID)
	if packID == "" {
		return client.Description{}, badInput("pack_id is required")
	}
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxDescriptionChars {
		return client.Description{}, badInput(fmt.Sprintf("the description can be at most %d characters", maxDescriptionChars))
	}
	d, err := s.cli.SetDescription(ctx, packID, text, s.author())
	if err != nil {
		return client.Description{}, fmt.Errorf("cannot save the description: %w", err)
	}
	return d, nil
}

// AddPackComment posts a comment on a shared pack, signed with this PC's name.
func (s *Service) AddPackComment(ctx context.Context, packID, text string) (client.Comment, error) {
	if err := s.requireToken(); err != nil {
		return client.Comment{}, err
	}
	packID = strings.TrimSpace(packID)
	if packID == "" {
		return client.Comment{}, badInput("pack_id is required")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return client.Comment{}, badInput("a comment needs some text")
	}
	if utf8.RuneCountInString(text) > maxCommentChars {
		return client.Comment{}, badInput(fmt.Sprintf("a comment can be at most %d characters", maxCommentChars))
	}
	c, err := s.cli.AddComment(ctx, packID, text, s.author())
	if err != nil {
		return client.Comment{}, fmt.Errorf("cannot post the comment: %w", err)
	}
	return c, nil
}

// DeletePackComment removes one comment from a shared pack.
func (s *Service) DeletePackComment(ctx context.Context, packID string, id int64) error {
	if err := s.requireToken(); err != nil {
		return err
	}
	packID = strings.TrimSpace(packID)
	if packID == "" {
		return badInput("pack_id is required")
	}
	if id <= 0 {
		return badInput("id is required")
	}
	if err := s.cli.DeleteComment(ctx, packID, id); err != nil {
		return fmt.Errorf("cannot delete the comment: %w", err)
	}
	return nil
}

// author is the name this PC signs descriptions and comments with.
func (s *Service) author() string {
	return client.CleanName(s.opts.Config.PCName)
}
