-- One row per decoded histogram point in a non-overlapping collection window.
WITH series(instrument, unit) AS (VALUES
  ('metry.gen_ai.operation.duration', 's'),
  ('gen_ai.client.inference.operation.input_tokens', '{token}'),
  ('gen_ai.client.inference.operation.output_tokens', '{token}'),
  ('gen_ai.execute_tool.duration', 's'),
  ('gen_ai.client.operation.duration', 's'),
  ('metry.gen_ai.invocation.duration', 's')
)
SELECT s.instrument, s.unit, COALESCE(SUM(h.samples), 0) AS samples, SUM(h.total) AS total
FROM series s LEFT JOIN histograms h
  ON h.instrument = s.instrument AND h.unit = s.unit
 AND h.scope_name = 'metry/genai'
 AND h.scope_version = 'semconv-genai-e07f4eb+metry-v1'
 AND h.schema_url = 'https://opentelemetry.io/schemas/gen-ai-dev/1.42.0-dev'
GROUP BY s.instrument, s.unit ORDER BY s.instrument;
