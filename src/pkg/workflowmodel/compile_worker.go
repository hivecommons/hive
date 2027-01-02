package workflowmodel

// worker compiles spec.worker.
func (c *compiler) worker() {
	w, errs := CompileWorker(c.m.Spec.Worker)
	for _, e := range errs {
		c.errorf(CodeBadWorker, "spec.worker", "%s", e)
	}
	c.p.Worker = w
}

// cadences compiles spec.cadences.
func (c *compiler) cadences() {
	cs, errs := CompileCadences(c.m.Spec.Cadences)
	for _, e := range errs {
		c.errorf(CodeBadCadence, "spec.cadences", "%s", e)
	}
	c.p.Cadences = cs
}

// rolePolicies compiles spec.rolePolicies. Whether the hive has each named
// policy is checked where the workflow is bound, not here: the compiler
// knows the document, not the hive (CheckRolePolicies).
func (c *compiler) rolePolicies() {
	errs := CompileRolePolicies(c.m.Spec.RolePolicies)
	for _, e := range errs {
		c.errorf(CodeBadRolePolicy, "spec.rolePolicies", "%s", e)
	}
	c.p.RolePolicies = c.m.Spec.RolePolicies.Policies
}
