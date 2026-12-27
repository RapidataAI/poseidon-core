ALTER TABLE memory.lessons DROP CONSTRAINT IF EXISTS lessons_status_check;
ALTER TABLE memory.lessons ADD CONSTRAINT lessons_status_check
  CHECK (status IN ('open', 'live', 'retired', 'promoted', 'dismissed'));
-- trigger is an RE2 over the shell command. since is the last change of status: only hits and reports after it count.
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS trigger text NOT NULL DEFAULT '';
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS since timestamptz NOT NULL DEFAULT now();
-- round counts the times it went live: a report on an earlier one, with another trigger, is not about this one.
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS round int NOT NULL DEFAULT 0;
-- failed_trigger was shown for unrelated commands: a lesson gets one more, and not the same.
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS failed_trigger text NOT NULL DEFAULT '';
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS reason text NOT NULL DEFAULT '';
-- When its time to be found useful last started again: a report that it helped. It moves along while none is shown.
ALTER TABLE memory.lessons ADD COLUMN IF NOT EXISTS confirmed_at timestamptz;
-- verified: the gateway found the quoted passage in the person's own memory.
ALTER TABLE memory.lesson_hits ADD COLUMN IF NOT EXISTS verified boolean NOT NULL DEFAULT false;

-- What a person's agents last said of a lesson they were shown.
CREATE TABLE IF NOT EXISTS memory.lesson_reports (
  lesson_id bigint      NOT NULL REFERENCES memory.lessons (id) ON DELETE CASCADE,
  owner_id  text        NOT NULL,
  verdict   text        NOT NULL CHECK (verdict IN ('helped', 'off', 'wrong')),
  at        timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (lesson_id, owner_id)
);

-- What counts of a lesson's reports: those since its last change of status, for 30 days.
CREATE OR REPLACE VIEW memory.lesson_votes AS
SELECT l.id AS lesson_id,
       count(*) FILTER (WHERE r.verdict = 'helped') AS helped,
       count(*) FILTER (WHERE r.verdict = 'off') AS off,
       count(*) FILTER (WHERE r.verdict = 'wrong') AS wrong
FROM memory.lessons l
LEFT JOIN memory.lesson_reports r ON r.lesson_id = l.id AND r.at > l.since AND r.at > now() - interval '30 days'
GROUP BY l.id;
