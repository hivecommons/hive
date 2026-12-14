package substrateapi

import (
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// The phase-3 fields (hivecommons/hive#17933) must keep upstream's field
// numbers (api/ateapi/v1/ateapi.proto, Substrate v1.0.x), or ate-api-server
// would read hive's actor-JWT rule and trust-bundle volume as something else.
func TestPhase3FieldNumbersMatchUpstream(t *testing.T) {
	cases := []struct {
		msg   protoreflect.MessageDescriptor
		field protoreflect.Name
		num   protoreflect.FieldNumber
	}{
		{(&HttpsRule{}).ProtoReflect().Descriptor(), "effects", 3},
		{(&HttpRuleEffects{}).ProtoReflect().Descriptor(), "replace_headers", 1},
		{(&CredentialHeader{}).ProtoReflect().Descriptor(), "header", 1},
		{(&CredentialHeader{}).ProtoReflect().Descriptor(), "prefix", 2},
		{(&CredentialHeader{}).ProtoReflect().Descriptor(), "actor_jwt", 4},
		{(&ActorJwtSource{}).ProtoReflect().Descriptor(), "audiences", 1},
		{(&ActorJwtSource{}).ProtoReflect().Descriptor(), "expiration_seconds", 2},
		{(&Volume{}).ProtoReflect().Descriptor(), "system_info", 4},
		{(&SystemInfoVolumeSource{}).ProtoReflect().Descriptor(), "data_sources", 1},
		{(&SystemInfoDataSource{}).ProtoReflect().Descriptor(), "trust_bundle", 2},
		{(&TrustBundleDataSource{}).ProtoReflect().Descriptor(), "names", 1},
		{(&TrustBundleDataSource{}).ProtoReflect().Descriptor(), "path", 2},
	}
	for _, c := range cases {
		fd := c.msg.Fields().ByName(c.field)
		if fd == nil {
			t.Errorf("%s has no field %s", c.msg.FullName(), c.field)
			continue
		}
		if fd.Number() != c.num {
			t.Errorf("%s.%s is field %d, upstream is %d", c.msg.FullName(), c.field, fd.Number(), c.num)
		}
	}
	if fd := (&CredentialHeader{}).ProtoReflect().Descriptor().Fields().ByNumber(3); fd != nil {
		t.Errorf("CredentialHeader field 3 (credential_uri) is declared; hive never sends a stored credential")
	}
}
