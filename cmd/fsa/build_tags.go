package main

func buildTags() []string {
	if compiledFaceTag {
		return []string{"opencv"}
	}
	return []string{}
}
