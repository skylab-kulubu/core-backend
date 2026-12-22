package authz

// EventMessageReaderOnly prevents a reader from sending or cancelling
// through a team or personal assignment. The reader root still vetoes a
// write when the token lacks global:read. YK and ADMIN can hold both roles.
// This check never grants access to a message.
func EventMessageReaderOnly(az Authorizer, p Principal) bool {
	return az.PrivilegedReaderOnly(p) ||
		(az.Permitted(p, RoleGlobalRead) && !az.Permitted(p, RoleEventManage))
}
