package server

const (
	navProtos = "protos"
	navUsers  = "users"
)

type navStat struct {
	Label  string
	Value  int
	Accent bool
}

type adminNav struct {
	Active    string
	OpenTotal int
	Stats     []navStat
}
