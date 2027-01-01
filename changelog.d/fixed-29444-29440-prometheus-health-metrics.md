- The PrometheusRule integrity check now verifies that every `hive_*` metric
  used by an alert is exported by `/metrics`, preventing silently ineffective
  alerts after an emitter is renamed or removed
  ([#29440](https://github.com/hivecommons/hive/issues/29440)).
