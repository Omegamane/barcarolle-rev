// Package gamedata embeds tables generated from the client dump (re/current, v1.23.0) by tools/gen_server_tables.py.
package gamedata

import _ "embed"

// MasterTypes is {"<MasterDataType id>": "<name>"}.
//
//go:embed master_types.json
var MasterTypes []byte

// UserData is {"<Class>": [[field, kind, csharpType], ...]} for every UserDataBase class.
//
//go:embed userdata.json
var UserData []byte

// Responses is {"<Endpoint>": {"keys": [...], "outs": [[type, name], ...]}} from the extract functions.
//
//go:embed responses.json
var Responses []byte

// Endpoints is {"<Endpoint>": {"auth": bool, "extract": bool}} for every endpoint the client sends.
//
//go:embed endpoints.json
var Endpoints []byte

// Gacha is the rebuilt Gacha master table, {"header": [...], "rows": [[...]], ...}, from
// tools/gen_gacha.py (the device cache never saved m!42).
//
//go:embed gacha.json
var Gacha []byte

// Mission is an authored replacement for the Mission master table (the original is lost; the
// device cache never saved m!40), from tools/gen_missions.py.
//
//go:embed mission.json
var Mission []byte
