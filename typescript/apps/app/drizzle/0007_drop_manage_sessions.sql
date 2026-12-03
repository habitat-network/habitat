-- A group has one session in the app, which an admin connected; the
-- per-member "manage" sessions of a group (keyed manage:<member>|<group>)
-- are no longer used.
DELETE FROM `oauth_sessions` WHERE `did` LIKE 'manage:%';
