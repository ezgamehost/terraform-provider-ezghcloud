package validate

import "regexp"

var projectID = regexp.MustCompile(`^(prj_[a-z0-9]{12}|[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})$`)

// ProjectID accepts both project path formats. References embedded in a
// request body, such as a share recipient, still require the prj_ form.
func ProjectID(s string) bool {
	return projectID.MatchString(s)
}
