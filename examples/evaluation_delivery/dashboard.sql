-- Host view for one selected interval, service and environment.
-- Each row holds a reset-adjusted counter increase for one label set.
WITH checks AS (
 SELECT SUM(CASE WHEN verdict='pass' THEN delta ELSE 0 END) AS passed,
        SUM(CASE WHEN verdict IN ('pass','fail') THEN delta ELSE 0 END) AS scored,
        SUM(delta) AS completed
 FROM counter_increases
 WHERE metric='app_checks_total' AND check_version='message_usability_v1'
   AND verdict IN ('pass','fail','skipped','error')
)
SELECT 1.0 * passed / NULLIF(scored,0) AS pass_rate,
       1.0 * scored / NULLIF(completed,0) AS coverage
FROM checks;
