-- Create "ai_conversations" table
CREATE TABLE `ai_conversations` (`id` text,`user_id` text NOT NULL,`title` text NOT NULL,`created_at` time NOT NULL,`updated_at` time NOT NULL,PRIMARY KEY (`id`));
-- Create index "idx_ai_conversations_updated_at" to table: "ai_conversations"
CREATE INDEX `idx_ai_conversations_updated_at` ON `ai_conversations` (`updated_at`);
-- Create index "idx_ai_conversations_user_id" to table: "ai_conversations"
CREATE INDEX `idx_ai_conversations_user_id` ON `ai_conversations` (`user_id`);
-- Create "ai_messages" table
CREATE TABLE `ai_messages` (`id` text,`conversation_id` text NOT NULL,`user_id` text NOT NULL,`seq` integer NOT NULL,`role` text NOT NULL,`content` text NOT NULL DEFAULT "",`thinking` text NOT NULL DEFAULT "",`thinking_ms` integer NOT NULL DEFAULT 0,`tool_calls_json` text NOT NULL DEFAULT "",`tool_call_id` text NOT NULL DEFAULT "",`tool_name` text NOT NULL DEFAULT "",`tool_title` text NOT NULL DEFAULT "",`is_error` numeric NOT NULL DEFAULT false,`duration_ms` integer NOT NULL DEFAULT 0,`error` text NOT NULL DEFAULT "",`created_at` time NOT NULL,PRIMARY KEY (`id`));
-- Create index "idx_ai_messages_seq" to table: "ai_messages"
CREATE INDEX `idx_ai_messages_seq` ON `ai_messages` (`seq`);
-- Create index "idx_ai_messages_user_id" to table: "ai_messages"
CREATE INDEX `idx_ai_messages_user_id` ON `ai_messages` (`user_id`);
-- Create index "idx_ai_messages_conversation_id" to table: "ai_messages"
CREATE INDEX `idx_ai_messages_conversation_id` ON `ai_messages` (`conversation_id`);
-- Create "ai_tool_approvals" table
CREATE TABLE `ai_tool_approvals` (`id` text,`conversation_id` text NOT NULL,`user_id` text NOT NULL,`assistant_message_id` text NOT NULL,`tool_call_id` text NOT NULL,`tool_name` text NOT NULL,`tool_title` text NOT NULL,`arguments_json` text NOT NULL,`capability` text NOT NULL,`destructive` numeric NOT NULL DEFAULT false,`status` text NOT NULL DEFAULT "pending",`expires_at` time NOT NULL,`resolved_at` time,`created_at` time NOT NULL,PRIMARY KEY (`id`));
-- Create index "idx_ai_tool_approvals_expires_at" to table: "ai_tool_approvals"
CREATE INDEX `idx_ai_tool_approvals_expires_at` ON `ai_tool_approvals` (`expires_at`);
-- Create index "idx_ai_tool_approvals_status" to table: "ai_tool_approvals"
CREATE INDEX `idx_ai_tool_approvals_status` ON `ai_tool_approvals` (`status`);
-- Create index "idx_ai_tool_approvals_assistant_message_id" to table: "ai_tool_approvals"
CREATE INDEX `idx_ai_tool_approvals_assistant_message_id` ON `ai_tool_approvals` (`assistant_message_id`);
-- Create index "idx_ai_tool_approvals_user_id" to table: "ai_tool_approvals"
CREATE INDEX `idx_ai_tool_approvals_user_id` ON `ai_tool_approvals` (`user_id`);
-- Create index "idx_ai_tool_approvals_conversation_id" to table: "ai_tool_approvals"
CREATE INDEX `idx_ai_tool_approvals_conversation_id` ON `ai_tool_approvals` (`conversation_id`);
