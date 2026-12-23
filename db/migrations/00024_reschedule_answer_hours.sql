-- +goose Up
-- How long a customer has to answer a move before silence counts as yes
-- (#99, docs/architecture.md §16, §27): set by the owner, 12 hours unless
-- changed. At least an hour, to read the message and answer; at most three
-- days, so the kitchen knows soon who comes on the new day. The 12 only
-- fills the rows already there: defaults live in Go (§9.5).
alter table schedule_settings
    add column reschedule_answer_hours int not null default 12 check (reschedule_answer_hours between 1 and 72);
alter table schedule_settings alter column reschedule_answer_hours drop default;

-- +goose Down
alter table schedule_settings drop column reschedule_answer_hours;
