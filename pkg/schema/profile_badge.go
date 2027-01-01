package schema

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Profile badges (issue #3789, docs/design/profile-badges.md): a small emblem
// an operator makes and gives to a person or an agent. A badge gives no
// rights, and no code may decide anything by one. It is called a profile badge
// in code because "badge" already means the identity marks and the unread
// count.
//
//	GET    /v1/badges                              -> ListProfileBadgesResponseV1
//	POST   /v1/badges       ProfileBadgeRequestV1  -> ProfileBadgeV1 (201)
//	PUT    /v1/badges/{id}  ProfileBadgeRequestV1  -> ProfileBadgeV1
//	DELETE /v1/badges/{id}                         -> 204
//	PUT, DELETE /v1/principals/{id}/badges/{badge_id} -> 204, no body
//
// Everyone else learns of a badge only from the member rows that carry it
// (ServerMemberV1.Badges, ChannelMemberV1.Badges).
//
// These are new types and optional fields; nothing published changes
// (additive, no version bump). They are REST bodies, versioned by the V1 type
// suffix, and carry no schema-name field.
//
// What this package checks of a badge's name is its form: length and
// characters (ValidateProfileBadgeName). The rest is the server's: whether it
// holds a reserved word, or is another badge's name. Both compare look-alike
// letters, which needs the server's tables (internal/server/names), and each
// has an error code of its own.

const (
	// MaxProfileBadges is how many badges a server holds.
	MaxProfileBadges = 50
	// MaxProfileBadgesPerPrincipal is how many badges one person or agent
	// wears, and so how many a member row carries.
	MaxProfileBadgesPerPrincipal = 10
	// MaxProfileBadgeNameLength is the longest badge name, in characters.
	MaxProfileBadgeNameLength = 24
)

// ProfileBadgeNamePattern is the characters of a badge's name: letters of any
// script with their accents, digits, spaces between them, and - ' & . ! +.
// Brackets are out because a terminal draws the identity marks in brackets,
// and emoji because a badge must not be imitated in a name. The web client's
// validator uses the same pattern. It says nothing of length, nor of the few
// letters that nobody can see (ValidateProfileBadgeName).
const ProfileBadgeNamePattern = `^(?:\p{L}[\p{Mn}\p{Mc}]*|[\p{Nd}'&.!+-])(?: *(?:\p{L}[\p{Mn}\p{Mc}]*|[\p{Nd}'&.!+-]))*$`

var profileBadgeName = regexp.MustCompile(ProfileBadgeNamePattern)

// The wire names of the profile badge error codes.
const (
	// ErrorCodeBadgeNotFound (HTTP 404): no badge has this id.
	ErrorCodeBadgeNotFound = "badge_not_found"
	// ErrorCodeBadgeNameTaken (HTTP 409): another badge has this name, or one
	// that looks the same.
	ErrorCodeBadgeNameTaken = "badge_name_taken"
	// ErrorCodeBadgeNameReserved (HTTP 400): the name holds a word that sounds
	// like authority, such as "admin", or one that looks like it.
	ErrorCodeBadgeNameReserved = "badge_name_reserved"
	// ErrorCodeTooManyBadges (HTTP 409): the server holds MaxProfileBadges
	// already, or the person wears MaxProfileBadgesPerPrincipal.
	ErrorCodeTooManyBadges = "too_many_badges"
)

// ProfileBadgeIcon is one of the built-in icons a badge can have. None of them
// may look like authority or like a live state (design §5): no crown, shield,
// key, gavel, tick, lock, robot, bell, warning sign, eye, microphone, camera,
// headphones or screen.
//
// The vocabulary is closed, only grows, and is client-tolerant: the server
// accepts exactly these values, and a client draws a round dot for one it does
// not know. It never refuses the row.
type ProfileBadgeIcon string

// The 20 icons of the first release, in the order a picker shows them.
const (
	ProfileBadgeIconStar    ProfileBadgeIcon = "star"
	ProfileBadgeIconHeart   ProfileBadgeIcon = "heart"
	ProfileBadgeIconFlame   ProfileBadgeIcon = "flame"
	ProfileBadgeIconBolt    ProfileBadgeIcon = "bolt"
	ProfileBadgeIconSun     ProfileBadgeIcon = "sun"
	ProfileBadgeIconMoon    ProfileBadgeIcon = "moon"
	ProfileBadgeIconLeaf    ProfileBadgeIcon = "leaf"
	ProfileBadgeIconFlower  ProfileBadgeIcon = "flower"
	ProfileBadgeIconPaw     ProfileBadgeIcon = "paw"
	ProfileBadgeIconCoffee  ProfileBadgeIcon = "coffee"
	ProfileBadgeIconCake    ProfileBadgeIcon = "cake"
	ProfileBadgeIconMusic   ProfileBadgeIcon = "music"
	ProfileBadgeIconDice    ProfileBadgeIcon = "dice"
	ProfileBadgeIconGamepad ProfileBadgeIcon = "gamepad"
	ProfileBadgeIconSword   ProfileBadgeIcon = "sword"
	ProfileBadgeIconBook    ProfileBadgeIcon = "book"
	ProfileBadgeIconBrush   ProfileBadgeIcon = "brush"
	ProfileBadgeIconRocket  ProfileBadgeIcon = "rocket"
	ProfileBadgeIconTrophy  ProfileBadgeIcon = "trophy"
	ProfileBadgeIconBug     ProfileBadgeIcon = "bug"
)

// Valid reports whether i is a known icon.
func (i ProfileBadgeIcon) Valid() bool {
	switch i {
	case ProfileBadgeIconStar, ProfileBadgeIconHeart, ProfileBadgeIconFlame, ProfileBadgeIconBolt,
		ProfileBadgeIconSun, ProfileBadgeIconMoon, ProfileBadgeIconLeaf, ProfileBadgeIconFlower,
		ProfileBadgeIconPaw, ProfileBadgeIconCoffee, ProfileBadgeIconCake, ProfileBadgeIconMusic,
		ProfileBadgeIconDice, ProfileBadgeIconGamepad, ProfileBadgeIconSword, ProfileBadgeIconBook,
		ProfileBadgeIconBrush, ProfileBadgeIconRocket, ProfileBadgeIconTrophy, ProfileBadgeIconBug:
		return true
	}
	return false
}

// ProfileBadgeColour is a badge's colour: the six accent colours a page can
// have. Red and yellow are out, because they mean danger and warning.
//
// Closed, growing and client-tolerant as ProfileBadgeIcon is: a client uses
// the text colour for one it does not know.
type ProfileBadgeColour string

// The badge colours.
const (
	ProfileBadgeColourGreen  ProfileBadgeColour = "green"
	ProfileBadgeColourBlue   ProfileBadgeColour = "blue"
	ProfileBadgeColourViolet ProfileBadgeColour = "violet"
	ProfileBadgeColourPink   ProfileBadgeColour = "pink"
	ProfileBadgeColourOrange ProfileBadgeColour = "orange"
	ProfileBadgeColourCyan   ProfileBadgeColour = "cyan"
)

// Valid reports whether c is a known colour.
func (c ProfileBadgeColour) Valid() bool {
	switch c {
	case ProfileBadgeColourGreen, ProfileBadgeColourBlue, ProfileBadgeColourViolet,
		ProfileBadgeColourPink, ProfileBadgeColourOrange, ProfileBadgeColourCyan:
		return true
	}
	return false
}

// ProfileBadgeV1 is a badge as a member row carries it, and what creating or
// changing one answers.
type ProfileBadgeV1 struct {
	ID     int64              `json:"id"`
	Name   string             `json:"name"`
	Icon   ProfileBadgeIcon   `json:"icon"`
	Colour ProfileBadgeColour `json:"colour"`
	// Beside marks the badge drawn beside the wearer's name: true on at most
	// one badge of a row, and on none when no badge is to be drawn there. The
	// server decides it, so a client needs no rule of its own. Omitted when
	// false, and in the answer to a create or a change, which has no wearer.
	Beside bool `json:"beside,omitempty"`
}

// Validate reports whether a received badge is well-formed: a positive id, and
// a name, an icon and a colour that are there. It does not judge which icon or
// colour, nor the name's characters: a later server may know more of them, and
// a reader must not refuse a person's row for it.
func (b ProfileBadgeV1) Validate() error {
	return validateReceivedBadge(b.ID, b.Name, b.Icon, b.Colour)
}

func validateReceivedBadge(id int64, name string, icon ProfileBadgeIcon, colour ProfileBadgeColour) error {
	switch {
	case id <= 0:
		return fmt.Errorf("schema: profile badge id must be positive, got %d", id)
	case strings.TrimSpace(name) == "":
		return fmt.Errorf("schema: profile badge %d name is required", id)
	case icon == "":
		return fmt.Errorf("schema: profile badge %d icon is required", id)
	case colour == "":
		return fmt.Errorf("schema: profile badge %d colour is required", id)
	}
	return nil
}

// validateRowBadges checks the badges of one member row: at most
// MaxProfileBadgesPerPrincipal, each well-formed and there once, and at most
// one beside the name. Their order, newest first, cannot be checked: a badge
// does not say when it was given.
func validateRowBadges(badges []ProfileBadgeV1) error {
	if len(badges) > MaxProfileBadgesPerPrincipal {
		return fmt.Errorf("schema: a member carries at most %d badges, got %d", MaxProfileBadgesPerPrincipal, len(badges))
	}
	seen := make(map[int64]struct{}, len(badges))
	beside := false
	for _, b := range badges {
		if err := b.Validate(); err != nil {
			return err
		}
		if _, dup := seen[b.ID]; dup {
			return fmt.Errorf("schema: profile badge %d is listed twice", b.ID)
		}
		seen[b.ID] = struct{}{}
		if b.Beside && beside {
			return errors.New("schema: at most one badge of a member is beside the name")
		}
		beside = beside || b.Beside
	}
	return nil
}

// ProfileBadgeEntryV1 is one badge of GET /v1/badges: the badge, and how many
// people and agents hold it.
type ProfileBadgeEntryV1 struct {
	ID     int64              `json:"id"`
	Name   string             `json:"name"`
	Icon   ProfileBadgeIcon   `json:"icon"`
	Colour ProfileBadgeColour `json:"colour"`
	// Holders counts everyone who loses the badge when it is deleted, so a
	// disabled account, which keeps its badges, is in it.
	Holders int64 `json:"holders"`
}

// Validate is ProfileBadgeV1's, and holders must not be negative.
func (b ProfileBadgeEntryV1) Validate() error {
	if err := validateReceivedBadge(b.ID, b.Name, b.Icon, b.Colour); err != nil {
		return err
	}
	if b.Holders < 0 {
		return fmt.Errorf("schema: profile badge %d holders must not be negative, got %d", b.ID, b.Holders)
	}
	return nil
}

// ListProfileBadgesResponseV1 is the body of GET /v1/badges: every badge of the
// server, for a holder of manage_members. Badges is always a JSON array (empty
// when none), ordered by id, of at most MaxProfileBadges.
type ListProfileBadgesResponseV1 struct {
	Badges []ProfileBadgeEntryV1 `json:"badges"`
}

// Validate reports whether the list is well-formed: a non-nil array of at most
// MaxProfileBadges valid entries in strictly ascending id order.
func (l ListProfileBadgesResponseV1) Validate() error {
	if l.Badges == nil {
		return errors.New("schema: profile badges must be an array, not null")
	}
	if len(l.Badges) > MaxProfileBadges {
		return fmt.Errorf("schema: a server holds at most %d profile badges, got %d", MaxProfileBadges, len(l.Badges))
	}
	for i, b := range l.Badges {
		if err := b.Validate(); err != nil {
			return err
		}
		if i > 0 && b.ID <= l.Badges[i-1].ID {
			return errors.New("schema: profile badges must be in ascending id order, without repeats")
		}
	}
	return nil
}

// ProfileBadgeRequestV1 is the body of POST /v1/badges and of PUT
// /v1/badges/{id}, which replaces all three. Every field is required.
type ProfileBadgeRequestV1 struct {
	Name   string             `json:"name"`
	Icon   ProfileBadgeIcon   `json:"icon"`
	Colour ProfileBadgeColour `json:"colour"`
}

// Validate reports whether the request may be tried: a name of the right form
// (ValidateProfileBadgeName), and an icon and a colour this version knows.
// Unlike a received row, a request naming an unknown one is refused. A request
// that passes can still be refused by the server for its name
// (ErrorCodeBadgeNameReserved, ErrorCodeBadgeNameTaken).
func (r ProfileBadgeRequestV1) Validate() error {
	if err := ValidateProfileBadgeName(r.Name); err != nil {
		return err
	}
	if !r.Icon.Valid() {
		return fmt.Errorf("schema: badge icon must be one of: %s", strings.Join(Vocabularies["ProfileBadgeIcon"], ", "))
	}
	if !r.Colour.Valid() {
		return fmt.Errorf("schema: badge colour must be one of: %s", strings.Join(Vocabularies["ProfileBadgeColour"], ", "))
	}
	return nil
}

// ValidateProfileBadgeName reports whether name has the form of a badge's
// name: 1 to MaxProfileBadgeNameLength characters of ProfileBadgeNamePattern,
// with no space at either end and none that a reader cannot see. Unicode calls
// a few invisible characters letters or accents (the Hangul fillers, the
// variation selectors); they are refused, so a name is never blank to a reader.
// Errors never echo the name: it may be hostile.
func ValidateProfileBadgeName(name string) error {
	n := utf8.RuneCountInString(name)
	if n == 0 || n > MaxProfileBadgeNameLength {
		return fmt.Errorf("schema: badge name must be 1 to %d characters, got %d", MaxProfileBadgeNameLength, n)
	}
	invisible := strings.ContainsFunc(name, func(c rune) bool {
		return unicode.In(c, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	})
	if invisible || !utf8.ValidString(name) || !profileBadgeName.MatchString(name) {
		return errors.New("schema: badge name may contain only letters, digits, - ' & . ! + and spaces between them")
	}
	return nil
}
