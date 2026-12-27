package serve

import "github.com/vismod/vismod/internal/moderate/moderatetest"

type scriptedModerator = moderatetest.Scripted

var (
	scanConfig = moderatetest.Config
	writeInput = moderatetest.WriteInput
)
