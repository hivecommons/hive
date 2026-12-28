package config

import "gopkg.in/yaml.v3"

// governor.logging.compress defaults to on, and the default used to be
// applied whenever the value was false. A plain bool cannot tell "not set"
// from "set to false", so an operator who turned compression off in Settings
// had it saved as false and turned back on by the next load: the save
// answered 200 and did not survive a restart (hivecommons/hive#27678).
// LoggingConfig now remembers that the key was written.

const loggingCompressKey = "compress"

// UnmarshalYAML decodes the logging block and notes whether it carries
// compress, so applyDefaults turns compression on only for a config that
// does not mention it.
func (l *LoggingConfig) UnmarshalYAML(value *yaml.Node) error {
	type plain LoggingConfig
	if err := value.Decode((*plain)(l)); err != nil {
		return err
	}
	if value.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(value.Content); i += 2 {
			if value.Content[i].Value == loggingCompressKey {
				l.compressSet = true
			}
		}
	}
	return nil
}

// SetCompress sets governor.logging.compress as an explicit choice: a false
// set here is kept by applyDefaults and by the next load of the saved file.
func (l *LoggingConfig) SetCompress(on bool) {
	l.Compress = on
	l.compressSet = true
}
