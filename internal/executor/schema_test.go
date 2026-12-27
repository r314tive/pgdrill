package executor

import "testing"

func TestMigrationChecksumIsStable(t *testing.T) {
	want := map[string]string{
		migrationV1Name:  "30b7ce20fde76d79226ba826ce162ffc267e6d0fc8491fdef3e32a6a243de5c4",
		migrationV2Name:  "7c3982680b82fba2116d2723b437bbcaa9b04aa7f652a54151f19a3610ee1879",
		migrationV3Name:  "6651c66e8f88f45648f600d8e30aa80042c425bd909ccf1fa7d9173ec2b4d4e7",
		migrationV4Name:  "94bff437a948d87b727fe1eb36d2d614d9b2bfc1ef3a8c3861668acdbf3dc4b7",
		migrationV5Name:  "1ddc2c43587bedac0516990bfc2dfade9c958dd8f280aad6d1d4f8f9ee589fe1",
		migrationV6Name:  "fab7f565ae1abc91c2f8cc055643ee238c25279c5b4925543cf181ddf5fe8ff3",
		migrationV7Name:  "35cd29aff80c36563cae0c5a80398465d3619bff9dc7663217bdffbb9c224d95",
		migrationV8Name:  "174e5be4adfaf078fa3a040f94ebccc7cd0c2d5594e839454bd2fa5bc002d883",
		migrationV9Name:  "770262bbe0db436132a41fe473b603124799d6e6ca76267e5f11083a5366dbde",
		migrationV10Name: "a2dbb067893d3427721c7447fd878229cac24f717c5beb46f3877768dc2dca4d",
		migrationV11Name: "a1f7fcdb2bc7b058d8fa463540b45453b72783b54ddb6b4a538727c88e2ab579",
	}
	for _, migration := range schemaMigrations {
		got := migrationChecksum(migration.statement)
		if len(got) != 64 {
			t.Errorf("%s checksum length = %d, want 64", migration.name, len(got))
		}
		if got != want[migration.name] {
			t.Errorf("%s migration checksum = %q", migration.name, got)
		}
	}
}
