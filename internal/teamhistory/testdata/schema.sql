-- An invented source's schema, as phpMyAdmin writes one: the columns the import reads, and some it must never read.
SET SQL_MODE = "NO_AUTO_VALUE_ON_ZERO";
SET time_zone = "+00:00";
/*!40101 SET NAMES utf8mb4 */;

CREATE TABLE `users` (
  `id` int(11) NOT NULL,
  `name` varchar(100) DEFAULT 'a, (b)',
  `surname` varchar(100) DEFAULT NULL,
  `email` varchar(255) NOT NULL,
  `password` varchar(255) DEFAULT NULL,
  `about` text DEFAULT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `squads` (`id` int(11) NOT NULL, `code` varchar(20) NOT NULL);
CREATE TABLE `active_sessions` (
  `id` int(11) NOT NULL,
  `session_name` varchar(255) DEFAULT NULL,
  `created_at` timestamp NOT NULL DEFAULT current_timestamp(),
  `season` varchar(9) DEFAULT NULL,
  `squad_id` int(11) DEFAULT NULL
) ENGINE=InnoDB;
CREATE TABLE `attendance` (
  `id` int(11) NOT NULL,
  `student_id` int(11) DEFAULT NULL,
  `session_id` int(11) DEFAULT NULL,
  `meeting_date` date DEFAULT NULL,
  `status` enum('present','excused') DEFAULT 'present',
  `notes` text DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT current_timestamp()
);
CREATE TABLE `tasks` (
  `id` int(11) NOT NULL,
  `title` varchar(255) NOT NULL,
  `description` text DEFAULT NULL,
  `status` enum('todo','inprogress','done') DEFAULT 'todo',
  `due_date` date DEFAULT NULL,
  `assigned_to` int(11) DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT current_timestamp(),
  `module_id` int(11) DEFAULT NULL,
  `completed_at` datetime DEFAULT NULL,
  `season` varchar(9) DEFAULT NULL,
  `file_path` text DEFAULT NULL
);
CREATE TABLE `courses` (`id` int(11), `title` varchar(255), `description` text, `created_at` timestamp);
CREATE TABLE `course_modules` (
  `id` int(11), `course_id` int(11), `title` varchar(255), `subtitle` varchar(255), `duration` varchar(50),
  `start_date` date, `sort_order` int(11)
);
CREATE TABLE `user_progress` (`id` int(11), `user_id` int(11), `module_id` int(11), `is_completed` tinyint(1), `completed_at` timestamp);
CREATE TABLE `kaggle_courses` (`id` int(11), `course_name` varchar(255), `created_at` timestamp);
CREATE TABLE `kaggle_lessons` (
  `id` int(11), `course_id` int(11), `title` varchar(255), `description` text,
  `key_concepts` longtext CHECK (json_valid(`key_concepts`)), `syntax_rules` longtext, `code_snippets` longtext,
  `real_world_examples` longtext, `exercises` longtext, `sort_order` int(11)
);
ALTER TABLE `users`
  ADD PRIMARY KEY (`id`);

