package capture

// toplevelList is the part of ext_foreign_toplevel_list_v1 the Lister sends
// requests through. The generated binding proxy satisfies it.
type toplevelList interface {
	Stop() error
	Destroy() error
}
