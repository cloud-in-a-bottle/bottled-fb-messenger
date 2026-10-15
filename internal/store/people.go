package store

// BotFBID is the person that authors the bridge's own notices.
const BotFBID = "bot"

// Person returns the row ID for a Meta user, creating it if needed.
func (tx *Tx) Person(fbid string) (int64, error) {
	var id int64
	err := tx.queryRow(
		"INSERT INTO people (fbid, updated_at) VALUES (?, ?) ON CONFLICT (fbid) DO UPDATE SET fbid = fbid RETURNING id",
		fbid, nowMS(),
	).Scan(&id)
	return id, err
}

func (tx *Tx) SetSelf(fbid string) error {
	if _, err := tx.Person(fbid); err != nil {
		return err
	}
	_, err := tx.exec("UPDATE people SET is_self = (fbid = ?)", fbid)
	return err
}

func (tx *Tx) SelfPerson() (int64, error) {
	var id int64
	err := tx.queryRow("SELECT id FROM people WHERE is_self").Scan(&id)
	return id, err
}

func (tx *Tx) SetPersonName(fbid, name string) error {
	_, err := tx.exec(
		"INSERT INTO people (fbid, name, updated_at) VALUES (?, ?, ?) "+
			"ON CONFLICT (fbid) DO UPDATE SET name = excluded.name, updated_at = excluded.updated_at",
		fbid, nullString(name), nowMS(),
	)
	return err
}

func (tx *Tx) SetPersonAvatar(fbid, sha string) error {
	_, err := tx.exec(
		"INSERT INTO people (fbid, avatar_sha256, updated_at) VALUES (?, ?, ?) "+
			"ON CONFLICT (fbid) DO UPDATE SET avatar_sha256 = excluded.avatar_sha256, updated_at = excluded.updated_at",
		fbid, nullString(sha), nowMS(),
	)
	return err
}

func (tx *Tx) PersonName(personID int64) (string, error) {
	var name string
	err := tx.queryRow("SELECT coalesce(name, '') FROM people WHERE id = ?", personID).Scan(&name)
	return name, err
}
