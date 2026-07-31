-- Add 'processing' to the post_status ENUM to safely claim jobs 
-- without holding database transactions open during external API calls.
ALTER TYPE post_status ADD VALUE 'processing';