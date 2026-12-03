package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf16"
)

var ErrFormStale = errors.New("OpenCode question form is no longer pending")
var formID = regexp.MustCompile(`^frm_[a-zA-Z0-9_-]+$`)

type Form struct {
	ID        string         `json:"id"`
	SessionID string         `json:"sessionID"`
	Title     string         `json:"title"`
	Metadata  map[string]any `json:"metadata"`
	Fields    []FormField    `json:"fields"`
}

func (f *Form) UnmarshalJSON(b []byte) error {
	type form Form
	var value form
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return fmt.Errorf("unsupported OpenCode form: %w", err)
	}
	*f = Form(value)
	return nil
}

type FormOption struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type FormField struct {
	Key         string          `json:"key"`
	Type        string          `json:"type"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	Required    bool            `json:"required,omitempty"`
	Custom      bool            `json:"custom,omitempty"`
	Options     []FormOption    `json:"options"`
	MinLength   *int            `json:"minLength,omitempty"`
	MaxLength   *int            `json:"maxLength,omitempty"`
	MinItems    *int            `json:"minItems,omitempty"`
	MaxItems    *int            `json:"maxItems,omitempty"`
	Hidden      bool            `json:"hidden,omitempty"`
	When        json.RawMessage `json:"when,omitempty"`
	Format      string          `json:"format,omitempty"`
	Pattern     string          `json:"pattern,omitempty"`
	Default     json.RawMessage `json:"default,omitempty"`
	Placeholder string          `json:"placeholder,omitempty"`
}

func (f *FormField) UnmarshalJSON(b []byte) error {
	type field FormField
	var value field
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return fmt.Errorf("unsupported OpenCode form field: %w", err)
	}
	*f = FormField(value)
	return nil
}

func validateForm(form Form) error {
	if !formID.MatchString(form.ID) || !sessionID.MatchString(form.SessionID) || form.Metadata["kind"] != "question" {
		return errors.New("unsupported or unowned OpenCode form (expected a native question)")
	}
	if len(form.Fields) == 0 {
		return errors.New("OpenCode question has no fields")
	}
	keys := map[string]bool{}
	for _, f := range form.Fields {
		if f.Key == "" || keys[f.Key] {
			return errors.New("invalid or duplicate OpenCode question field")
		}
		keys[f.Key] = true
		if f.Type != "string" && f.Type != "multiselect" {
			return fmt.Errorf("unsupported OpenCode question field type %q", f.Type)
		}
		if f.Hidden || len(f.When) > 0 || f.Format != "" || f.Pattern != "" || len(f.Default) > 0 {
			return fmt.Errorf("unsupported OpenCode question constraints on %q", f.Key)
		}
		if f.Type == "string" && (f.MinItems != nil || f.MaxItems != nil) || f.Type == "multiselect" && (f.MinLength != nil || f.MaxLength != nil || f.Options == nil) {
			return fmt.Errorf("invalid OpenCode question constraints on %q", f.Key)
		}
		for _, n := range []*int{f.MinLength, f.MaxLength, f.MinItems, f.MaxItems} {
			if n != nil && *n < 0 {
				return fmt.Errorf("invalid OpenCode question limit on %q", f.Key)
			}
		}
		if f.MinLength != nil && f.MaxLength != nil && *f.MinLength > *f.MaxLength || f.MinItems != nil && f.MaxItems != nil && *f.MinItems > *f.MaxItems {
			return fmt.Errorf("invalid OpenCode question limits on %q", f.Key)
		}
		options := map[string]bool{}
		for _, o := range f.Options {
			if options[o.Value] {
				return fmt.Errorf("duplicate OpenCode question option on %q", f.Key)
			}
			options[o.Value] = true
		}
	}
	return nil
}

// ValidateFormAnswer validates supported native question fields; OpenCode remains authoritative.
func ValidateFormAnswer(form Form, answer map[string]any) error {
	if err := validateForm(form); err != nil {
		return err
	}
	if answer == nil {
		return errors.New("question answer must be an object")
	}
	fields := map[string]FormField{}
	for _, f := range form.Fields {
		fields[f.Key] = f
	}
	for key := range answer {
		if _, ok := fields[key]; !ok {
			return fmt.Errorf("unknown question field %q", key)
		}
	}
	for _, f := range form.Fields {
		v, ok := answer[f.Key]
		if !ok {
			if f.Required {
				return fmt.Errorf("question field %q is required", f.Key)
			}
			continue
		}
		allowed := func(s string) bool {
			if f.Options == nil || f.Custom {
				return true
			}
			for _, option := range f.Options {
				if option.Value == s {
					return true
				}
			}
			return false
		}
		if f.Type == "string" {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("question field %q must be a string", f.Key)
			}
			length := len(utf16.Encode([]rune(s)))
			if f.Required && length == 0 || f.MinLength != nil && length < *f.MinLength || f.MaxLength != nil && length > *f.MaxLength || !allowed(s) {
				return fmt.Errorf("invalid answer for question field %q", f.Key)
			}
			continue
		}
		var values []string
		switch list := v.(type) {
		case []string:
			if list == nil {
				return fmt.Errorf("question field %q must be an array of strings", f.Key)
			}
			values = list
		case []any:
			if list == nil {
				return fmt.Errorf("question field %q must be an array of strings", f.Key)
			}
			for _, item := range list {
				s, ok := item.(string)
				if !ok {
					return fmt.Errorf("question field %q must contain strings", f.Key)
				}
				values = append(values, s)
			}
		default:
			return fmt.Errorf("question field %q must be an array of strings", f.Key)
		}
		if f.Required && len(values) == 0 || f.MinItems != nil && len(values) < *f.MinItems || f.MaxItems != nil && len(values) > *f.MaxItems {
			return fmt.Errorf("invalid answer count for question field %q", f.Key)
		}
		for _, s := range values {
			if s == "" || !allowed(s) {
				return fmt.Errorf("invalid option for question field %q", f.Key)
			}
		}
	}
	return nil
}

func (c *Client) Forms(ctx context.Context, sid string) ([]Form, error) {
	if !sessionID.MatchString(sid) {
		return nil, errors.New("invalid session ID")
	}
	b, err := c.poll(ctx, "GET", "/api/session/"+sid+"/form", nil)
	if err != nil {
		return nil, err
	}
	var forms []Form
	if err = decode(b, &forms); err != nil {
		return nil, err
	}
	if forms == nil {
		return nil, errors.New("invalid OpenCode form list")
	}
	seen := map[string]bool{}
	for _, form := range forms {
		if form.SessionID != sid || seen[form.ID] {
			return nil, errors.New("OpenCode returned unexpected question owner or duplicate form")
		}
		if err = validateForm(form); err != nil {
			return nil, err
		}
		seen[form.ID] = true
	}
	return forms, nil
}

func staleForm(err error) error {
	var status *statusError
	if errors.As(err, &status) && (status.code == 404 || status.code == 409) {
		return fmt.Errorf("%w: %v", ErrFormStale, err)
	}
	return err
}

func (c *Client) AnswerForm(ctx context.Context, sid, fid string, answer map[string]any) error {
	if !sessionID.MatchString(sid) || !formID.MatchString(fid) {
		return errors.New("invalid session or form ID")
	}
	forms, err := c.Forms(ctx, sid)
	if err != nil {
		return staleForm(err)
	}
	for _, form := range forms {
		if form.ID != fid {
			continue
		}
		if err = ValidateFormAnswer(form, answer); err != nil {
			return err
		}
		_, err = c.poll(ctx, "POST", "/api/session/"+sid+"/form/"+fid+"/reply", map[string]any{"answer": answer})
		return staleForm(err)
	}
	return ErrFormStale
}

func (c *Client) questions(ctx context.Context, sid string, cb func(Event) error) (bool, error) {
	forms, err := c.Forms(ctx, sid)
	if err != nil {
		return false, err
	}
	if len(forms) == 0 {
		return false, nil
	}
	if cb == nil {
		return false, errors.New("OpenCode question requires a question handler")
	}
	id := forms[0].ID
	payload, err := json.Marshal(forms[0])
	if err != nil {
		return false, err
	}
	if err = cb(Event{Type: "question", Name: "question", Payload: payload}); err != nil {
		return false, err
	}
	forms, err = c.Forms(ctx, sid)
	if err != nil {
		return false, err
	}
	for _, form := range forms {
		if form.ID == id {
			return false, errors.New("OpenCode question handler returned without answering the pending form")
		}
	}
	return true, nil
}

func (c *Client) cancelForms(ctx context.Context, sid string) error {
	forms, err := c.Forms(ctx, sid)
	if err != nil {
		return err
	}
	for _, form := range forms {
		_, err = c.poll(ctx, "DELETE", "/api/session/"+sid+"/form/"+form.ID, nil)
		if err != nil && !errors.Is(staleForm(err), ErrFormStale) {
			return err
		}
	}
	return nil
}
