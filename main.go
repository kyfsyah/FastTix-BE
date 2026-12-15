package main

import (
	"context"
	"log"
	"os"

	"fasttix-backend/config"
	"fasttix-backend/routes"
	"fasttix-backend/services"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/joho/godotenv"
)

func main() {
	// Load .env file
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found, using OS environment variables")
	}

	// Connect to Database
	config.ConnectDB()

	// Ensure connection pool is closed on exit
	defer config.CloseDB()

	// Start background worker to expire unpaid online orders and restore ticket quotas
	expiryCtx, stopExpiryWorker := context.WithCancel(context.Background())
	expiryDone := services.StartOrderExpiryWorker(expiryCtx, config.DB, services.DefaultOrderExpiryInterval)
	defer func() {
		stopExpiryWorker()
		<-expiryDone
	}()

	// Initialize Fiber app (allow 5 MB file upload + multipart overhead)
	app := fiber.New(fiber.Config{
		BodyLimit: 6 * 1024 * 1024,
	})

	// Enable CORS
	app.Use(cors.New(cors.Config{
		AllowOrigins: "*",
		AllowHeaders: "Origin, Content-Type, Accept, Authorization",
		AllowMethods: "GET, POST, PUT, DELETE, OPTIONS",
	}))

	// Setup routes
	routes.SetupRoutes(app)

	// Port configuration
	port := os.Getenv("PORT")
	if port == "" {
		port = "8081"
	}

	// Start server
	log.Printf("Server is running on port %s\n", port)
	if err := app.Listen(":" + port); err != nil {
		log.Fatalf("Error starting server: %v", err)
	}
}
