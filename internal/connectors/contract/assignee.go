package contract

// AssigneeAttributes preserves the stable provider identity of an issue's
// assignee separately from its participants.
func AssigneeAttributes(assignee Party) []Attribute {
	if assignee.Handle == "" {
		return nil
	}
	out := []Attribute{{Name: "assignee_id", Value: assignee.Handle}}
	if assignee.Name != "" {
		out = append(out, Attribute{Name: "assignee_name", Value: assignee.Name})
	}
	return out
}

// Assignee returns a provider's normalized assignee, when one was known.
func Assignee(attributes []Attribute) Party {
	var out Party
	for _, attribute := range attributes {
		switch attribute.Name {
		case "assignee_id":
			out.Handle = attribute.Value
		case "assignee_name":
			out.Name = attribute.Value
		}
	}
	if out.Handle == "" {
		return Party{}
	}
	return out
}
