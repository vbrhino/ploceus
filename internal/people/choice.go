package people

// The repositories that a team chose for itself, in place of the organisations of the values: the entry "catalog" of its
// object, such as "example, other/shop".

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const catalogEntry = "catalog"

// MostOrganisations is what the values, and a choice of a team, can name; MostRepositories what a choice can name one by
// one.
const (
	MostOrganisations = 10
	MostRepositories  = 200
)

var (
	// OrganisationPattern and RepositoryPattern are what a name at GitHub looks like.
	OrganisationPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
	RepositoryPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// Choice is what a team chose. The zero value is nothing of its own: the default of the values.
type Choice struct {
	Repositories []string // organisations, and repositories as organisation/name; none twice in any case
	// Then the team gets nothing from any organisation.
	Unreadable bool
}

// same says whether a list is the own choice as it is shown: none of one that can't be read.
func (c Choice) same(shown []string) bool { return slices.Equal(c.Repositories, shown) }

// ParseChoice checks a choice, and gives it with each name once, in the spelling that came first.
func ParseChoice(parts []string) ([]string, error) {
	var choice []string
	seen, organisations, whole, repositories := map[string]bool{}, map[string]bool{}, map[string]bool{}, 0
	for _, part := range parts {
		part = strings.TrimSpace(part)
		organisation, name, one := strings.Cut(part, "/")
		if !OrganisationPattern.MatchString(organisation) || one && (!RepositoryPattern.MatchString(name) || name == "." || name == "..") {
			return nil, fmt.Errorf("%q is no organisation and no repository: write organisation, or organisation/name", part)
		}
		key := strings.ToLower(part)
		if seen[key] {
			continue
		}
		seen[key], organisations[strings.ToLower(organisation)] = true, true
		if one {
			repositories++
		} else {
			whole[strings.ToLower(organisation)] = true
		}
		choice = append(choice, part)
	}
	for _, part := range choice {
		if organisation, _, one := strings.Cut(part, "/"); one && whole[strings.ToLower(organisation)] {
			return nil, errors.New(organisation + " is chosen as a whole, so " + part + " says nothing; leave one of the two out")
		}
	}
	switch {
	case len(organisations) > MostOrganisations:
		return nil, fmt.Errorf("a team can choose from %d organisations at most", MostOrganisations)
	case repositories > MostRepositories:
		return nil, fmt.Errorf("a team can choose %d repositories at most; choose a whole organisation instead", MostRepositories)
	}
	return choice, nil
}

// readChoice reads the entry. What isn't a choice, also an empty text, is one that can't be read: this is about who may
// what, so doubt never reads as the default.
func readChoice(raw string) (Choice, error) {
	var parts []string
	for _, part := range strings.Split(raw, ",") {
		if strings.TrimSpace(part) != "" {
			parts = append(parts, part)
		}
	}
	choice, err := ParseChoice(parts)
	if err == nil && choice == nil {
		err = errors.New("it names nothing")
	}
	if err != nil {
		return Choice{Unreadable: true}, err
	}
	return Choice{Repositories: choice}, nil
}

// Choices are those of every team, by name.
func (d Directory) Choices() map[string]Choice {
	choices := map[string]Choice{}
	for name, t := range d.Teams {
		choices[name] = t.Choice
	}
	return choices
}

// chooseTeam writes the choice of a team, when what holds is still what who asks saw. An empty one takes the entry away.
func chooseTeam(c TeamChange, t Team) ([]Write, error) {
	if !t.Choice.same(c.ShownRepositories) {
		return nil, Changed("the repositories of team " + c.Team + " changed meanwhile; look at them again")
	}
	var to []string
	if len(c.Repositories) > 0 {
		var err error
		if to, err = ParseChoice(c.Repositories); err != nil {
			return nil, Denial(err.Error())
		}
	}
	w := teamWrite(c.Team, t)
	text, is := t.entries[catalogEntry]
	switch {
	case to == nil && is:
		w.Null = []string{catalogEntry}
	case to != nil && c.Team == All:
		return nil, Denial(`a team that is called "` + All + `" can't choose: in the catalog that means every team`)
	case to != nil && strings.Join(to, ", ") != text:
		w.Fields = map[string]string{catalogEntry: strings.Join(to, ", ")}
	default:
		return nil, nil
	}
	return []Write{w}, nil
}
